#include <adwaita.h>
#include <gtk/gtk.h>
#include "ipc_client.h"

typedef struct {
    AdwApplication *app;
    GtkWindow *window;
    AdwViewStack *stack;
    GtkListBox *devices_list;
    GtkListBox *transfers_list;
    GtkListBox *history_list;
    GtkLabel *staged_label;
    GtkLabel *identity_label;
    AdwBanner *error_banner;
    DropZoneIpc *ipc;
    GPtrArray *staged_paths;
    GHashTable *transfer_rows; /* transfer id -> TransferRow */
} AppState;

typedef struct {
    GtkWidget *row;
    GtkWidget *bar; /* GtkProgressBar */
} TransferRow;

typedef struct {
    AppState *st;
    guint timeout_id;
    gboolean done;
} QuitContext;

static void clear_listbox(GtkListBox *box) {
    GtkWidget *child;
    while ((child = gtk_widget_get_first_child(GTK_WIDGET(box))) != NULL) {
        gtk_list_box_remove(box, child);
    }
}

static char *format_bytes(gint64 bytes) {
    if (bytes < 0) bytes = 0;
    if (bytes < 1024) return g_strdup_printf("%lld B", (long long)bytes);
    if (bytes < 1024LL * 1024) return g_strdup_printf("%.1f KB", bytes / 1024.0);
    if (bytes < 1024LL * 1024 * 1024) return g_strdup_printf("%.1f MB", bytes / (1024.0 * 1024.0));
    return g_strdup_printf("%.2f GB", bytes / (1024.0 * 1024.0 * 1024.0));
}

static char *format_eta(gint64 seconds) {
    if (seconds < 60) return g_strdup_printf("%llds left", (long long)seconds);
    if (seconds < 3600) return g_strdup_printf("%lldm %llds left", (long long)(seconds / 60), (long long)(seconds % 60));
    return g_strdup_printf("%lldh %lldm left", (long long)(seconds / 3600), (long long)((seconds % 3600) / 60));
}

static gboolean is_terminal_state(const char *state) {
    return g_strcmp0(state, "completed") == 0 ||
           g_strcmp0(state, "failed") == 0 ||
           g_strcmp0(state, "cancelled") == 0 ||
           g_strcmp0(state, "declined") == 0;
}

static const char *state_label(const char *state) {
    if (g_strcmp0(state, "pending_approval") == 0) return "Waiting for approval";
    if (g_strcmp0(state, "connecting") == 0) return "Connecting";
    if (g_strcmp0(state, "transferring") == 0) return "Transferring";
    if (g_strcmp0(state, "paused") == 0) return "Paused";
    if (g_strcmp0(state, "completed") == 0) return "Completed";
    if (g_strcmp0(state, "failed") == 0) return "Failed";
    if (g_strcmp0(state, "cancelled") == 0) return "Cancelled";
    if (g_strcmp0(state, "declined") == 0) return "Declined";
    return state ? state : "Unknown";
}

static const char *direction_prefix(const char *direction) {
    return g_strcmp0(direction, "receive") == 0 ? "Receiving from" : "Sending to";
}

static char *format_progress_subtitle(const char *state, gint64 transferred, gint64 total,
                                      gint64 speed, gint64 eta, const char *file,
                                      int file_index, int file_count) {
    g_autofree char *done = format_bytes(transferred);
    g_autofree char *all = format_bytes(total);
    GString *s = g_string_new(NULL);

    g_string_append_printf(s, "%s • %s/%s", state_label(state), done, all);
    if (total > 0) g_string_append_printf(s, " (%d%%)", (int)(transferred * 100 / total));
    if (speed > 0) {
        g_autofree char *rate = format_bytes(speed);
        g_string_append_printf(s, " • %s/s", rate);
    }
    if (eta > 0) {
        g_autofree char *remaining = format_eta(eta);
        g_string_append_printf(s, " • %s", remaining);
    }
    if (file && *file) {
        if (file_count > 1) g_string_append_printf(s, " • %d/%d: %s", file_index, file_count, file);
        else g_string_append_printf(s, " • %s", file);
    }
    return g_string_free(s, FALSE);
}

static void append_placeholder(GtkListBox *box, const char *text) {
    GtkWidget *row = adw_action_row_new();
    adw_preferences_row_set_title(ADW_PREFERENCES_ROW(row), text);
    gtk_list_box_append(box, row);
}

static void update_staged_label(AppState *st) {
    if (st->staged_paths->len == 0) {
        gtk_label_set_text(st->staged_label, "Drop files or folders here, or choose files to send.");
    } else {
        g_autofree char *msg = g_strdup_printf("%u item(s) staged and ready to send", st->staged_paths->len);
        gtk_label_set_text(st->staged_label, msg);
    }
}

static void on_send_clicked(GtkButton *btn, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    const char *device_id = (const char *)g_object_get_data(G_OBJECT(btn), "device_id");
    if (!device_id || st->staged_paths->len == 0) {
        adw_banner_set_title(st->error_banner, "Stage files or folders first before sending.");
        adw_banner_set_revealed(st->error_banner, TRUE);
        return;
    }

    JsonBuilder *b = json_builder_new();
    json_builder_begin_object(b);
    json_builder_set_member_name(b, "target_device_id");
    json_builder_add_string_value(b, device_id);
    json_builder_set_member_name(b, "paths");
    json_builder_begin_array(b);
    for (guint i = 0; i < st->staged_paths->len; i++) {
        json_builder_add_string_value(b, g_ptr_array_index(st->staged_paths, i));
    }
    json_builder_end_array(b);
    json_builder_end_object(b);

    dropzone_ipc_call(st->ipc, "transfer.send", b, NULL, NULL);
    g_object_unref(b);
    g_ptr_array_set_size(st->staged_paths, 0);
    update_staged_label(st);
}

static void on_devices_loaded(JsonNode *result, const char *err, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    if (err || !result || !JSON_NODE_HOLDS_ARRAY(result)) return;

    clear_listbox(st->devices_list);
    JsonArray *arr = json_node_get_array(result);
    guint len = json_array_get_length(arr);
    if (len == 0) {
        GtkWidget *row = adw_action_row_new();
        adw_preferences_row_set_title(ADW_PREFERENCES_ROW(row), "Listening for nearby DropZone devices");
        adw_action_row_set_subtitle(ADW_ACTION_ROW(row), "Bluetooth LE &amp; mDNS discovery active");
        gtk_list_box_append(st->devices_list, row);
        return;
    }

    for (guint i = 0; i < len; i++) {
        JsonObject *dev = json_array_get_object_element(arr, i);
        const char *name = json_object_get_string_member_with_default(dev, "name", "Peer");
        const char *os = json_object_get_string_member_with_default(dev, "os", "unknown");
        const char *state = json_object_get_string_member_with_default(dev, "state", "DISCOVERING");
        const char *id = json_object_get_string_member_with_default(dev, "device_id", "");

        GtkWidget *row = adw_action_row_new();
        adw_preferences_row_set_title(ADW_PREFERENCES_ROW(row), name);
        g_autofree char *sub = g_strdup_printf("%s • %s", os, state);
        adw_action_row_set_subtitle(ADW_ACTION_ROW(row), sub);

        GtkWidget *send_btn = gtk_button_new_with_label("Send");
        gtk_widget_add_css_class(send_btn, "suggested-action");
        gtk_widget_set_valign(send_btn, GTK_ALIGN_CENTER);
        g_object_set_data_full(G_OBJECT(send_btn), "device_id", g_strdup(id), g_free);
        g_signal_connect(send_btn, "clicked", G_CALLBACK(on_send_clicked), st);
        adw_action_row_add_suffix(ADW_ACTION_ROW(row), send_btn);

        gtk_list_box_append(st->devices_list, row);
    }
}

static void refresh_devices(AppState *st) {
    dropzone_ipc_call(st->ipc, "devices.list", NULL, on_devices_loaded, st);
}

static gint64 manifest_total_bytes(JsonObject *obj) {
    JsonObject *manifest = json_object_get_object_member(obj, "manifest");
    if (!manifest) return 0;
    return json_object_get_int_member_with_default(manifest, "total_bytes", 0);
}

static void on_transfers_loaded(JsonNode *result, const char *err, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    if (err || !result || !JSON_NODE_HOLDS_ARRAY(result)) return;

    g_hash_table_remove_all(st->transfer_rows);
    clear_listbox(st->transfers_list);
    clear_listbox(st->history_list);

    JsonArray *arr = json_node_get_array(result);
    guint active = 0, history = 0;
    guint len = json_array_get_length(arr);
    for (guint i = 0; i < len; i++) {
        JsonNode *element = json_array_get_element(arr, i);
        if (!element || !JSON_NODE_HOLDS_OBJECT(element)) continue;
        JsonObject *obj = json_node_get_object(element);

        const char *tid = json_object_get_string_member_with_default(obj, "transfer_id", "");
        const char *direction = json_object_get_string_member_with_default(obj, "direction", "send");
        const char *peer = json_object_get_string_member_with_default(obj, "peer_name", "");
        const char *state = json_object_get_string_member_with_default(obj, "state", "unknown");
        const char *created = json_object_get_string_member_with_default(obj, "created_at", "");
        const char *error_msg = json_object_get_string_member_with_default(obj, "error_message", "");
        gint64 transferred = json_object_get_int_member_with_default(obj, "bytes_transferred", 0);
        gint64 total = manifest_total_bytes(obj);

        if (!*tid) continue;

        if (is_terminal_state(state)) {
            GtkWidget *row = adw_action_row_new();
            g_autofree char *title = g_strdup_printf("%s %s", direction_prefix(direction), peer && *peer ? peer : "peer");
            adw_preferences_row_set_title(ADW_PREFERENCES_ROW(row), title);

            g_autofree char *size = format_bytes(total > 0 ? total : transferred);
            g_autofree char *subtitle = g_strdup_printf("%s • %s%s%s",
                                                        state_label(state), size,
                                                        *error_msg ? " • " : "",
                                                        *error_msg ? error_msg : "");
            adw_action_row_set_subtitle(ADW_ACTION_ROW(row), subtitle);
            g_autofree char *when = g_strdup_printf("%s", created);
            if (*when) adw_action_row_add_suffix(ADW_ACTION_ROW(row), gtk_label_new(when));
            gtk_list_box_append(st->history_list, row);
            history++;
        } else {
            GtkWidget *row = adw_action_row_new();
            g_autofree char *title = g_strdup_printf("%s %s", direction_prefix(direction), peer && *peer ? peer : "peer");
            adw_preferences_row_set_title(ADW_PREFERENCES_ROW(row), title);

            g_autofree char *subtitle = format_progress_subtitle(state, transferred, total, 0, 0, NULL, 0, 0);
            adw_action_row_set_subtitle(ADW_ACTION_ROW(row), subtitle);

            GtkWidget *bar = gtk_progress_bar_new();
            gtk_widget_set_size_request(bar, 140, -1);
            gtk_widget_set_valign(bar, GTK_ALIGN_CENTER);
            gtk_progress_bar_set_fraction(GTK_PROGRESS_BAR(bar),
                                          total > 0 ? CLAMP((double)transferred / (double)total, 0.0, 1.0) : 0.0);
            adw_action_row_add_suffix(ADW_ACTION_ROW(row), bar);

            TransferRow *tr = g_new0(TransferRow, 1);
            tr->row = row;
            tr->bar = bar;
            g_hash_table_insert(st->transfer_rows, g_strdup(tid), tr);
            gtk_list_box_append(st->transfers_list, row);
            active++;
        }
    }

    if (active == 0) append_placeholder(st->transfers_list, "No active transfers right now");
    if (history == 0) append_placeholder(st->history_list, "Completed and past transfers will appear here");
}

static void refresh_transfers(AppState *st) {
    JsonBuilder *b = json_builder_new();
    json_builder_begin_object(b);
    json_builder_set_member_name(b, "include_completed");
    json_builder_add_boolean_value(b, TRUE);
    json_builder_end_object(b);
    dropzone_ipc_call(st->ipc, "transfer.list", b, on_transfers_loaded, st);
    g_object_unref(b);
}

static void on_transfer_progress(AppState *st, JsonNode *params) {
    if (!params || !JSON_NODE_HOLDS_OBJECT(params)) return;
    JsonObject *obj = json_node_get_object(params);
    const char *tid = json_object_get_string_member_with_default(obj, "transfer_id", "");
    if (!*tid) return;

    TransferRow *tr = g_hash_table_lookup(st->transfer_rows, tid);
    if (!tr) {
        /* A transfer we have not seen yet: reload the canonical list. */
        refresh_transfers(st);
        return;
    }

    gint64 transferred = json_object_get_int_member_with_default(obj, "bytes_transferred", 0);
    gint64 total = json_object_get_int_member_with_default(obj, "total_bytes", 0);
    gint64 speed = json_object_get_int_member_with_default(obj, "speed_bytes_per_sec", 0);
    gint64 eta = json_object_get_int_member_with_default(obj, "eta_seconds", 0);
    const char *file = json_object_get_string_member_with_default(obj, "current_file", "");
    int file_index = (int)json_object_get_int_member_with_default(obj, "file_index", 0);
    int file_count = (int)json_object_get_int_member_with_default(obj, "file_count", 0);

    gtk_progress_bar_set_fraction(GTK_PROGRESS_BAR(tr->bar),
                                  total > 0 ? CLAMP((double)transferred / (double)total, 0.0, 1.0) : 0.0);
    g_autofree char *subtitle = format_progress_subtitle("transferring", transferred, total, speed, eta,
                                                         file, file_index, file_count);
    adw_action_row_set_subtitle(ADW_ACTION_ROW(tr->row), subtitle);
}

static void on_incoming_response(AdwAlertDialog *dialog, GAsyncResult *res, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    const char *choice = adw_alert_dialog_choose_finish(dialog, res);
    const char *tid = (const char *)g_object_get_data(G_OBJECT(dialog), "transfer_id");
    if (!tid) return;

    JsonBuilder *b = json_builder_new();
    json_builder_begin_object(b);
    json_builder_set_member_name(b, "transfer_id");
    json_builder_add_string_value(b, tid);
    json_builder_end_object(b);

    if (g_strcmp0(choice, "accept") == 0) {
        dropzone_ipc_call(st->ipc, "transfer.accept", b, NULL, NULL);
    } else {
        dropzone_ipc_call(st->ipc, "transfer.reject", b, NULL, NULL);
    }
    g_object_unref(b);
}

static void on_ipc_notify(const char *method, JsonNode *params, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    if (g_strcmp0(method, "device.discovered") == 0 ||
        g_strcmp0(method, "device.updated") == 0 ||
        g_strcmp0(method, "device.lost") == 0) {
        refresh_devices(st);
    } else if (g_strcmp0(method, "transfer.incoming") == 0 && params && JSON_NODE_HOLDS_OBJECT(params)) {
        JsonObject *obj = json_node_get_object(params);
        const char *tid = json_object_get_string_member_with_default(obj, "transfer_id", "");
        JsonObject *sender = json_object_get_object_member(obj, "sender");
        const char *sname = json_object_get_string_member_with_default(sender, "name", "Unknown Device");
        const char *fp = json_object_get_string_member_with_default(sender, "fingerprint", "");
        gint64 count = json_object_get_int_member_with_default(obj, "file_count", 1);

        g_autofree char *body = g_strdup_printf("%s wants to send %lld file(s).\nSafety Fingerprint: %s",
                                                sname, (long long)count, fp);
        AdwDialog *dlg = adw_alert_dialog_new("Incoming Transfer Request", body);
        adw_alert_dialog_add_responses(ADW_ALERT_DIALOG(dlg),
                                       "decline", "Decline",
                                       "accept", "Accept",
                                       NULL);
        adw_alert_dialog_set_response_appearance(ADW_ALERT_DIALOG(dlg), "accept", ADW_RESPONSE_SUGGESTED);
        g_object_set_data_full(G_OBJECT(dlg), "transfer_id", g_strdup(tid), g_free);
        adw_alert_dialog_choose(ADW_ALERT_DIALOG(dlg), GTK_WIDGET(st->window), NULL,
                                (GAsyncReadyCallback)on_incoming_response, st);
    } else if (g_strcmp0(method, "transfer.progress") == 0) {
        on_transfer_progress(st, params);
    } else if (g_strcmp0(method, "transfer.state_changed") == 0) {
        /* State changes move transfers between the active and history lists. */
        refresh_transfers(st);
    }
}

static void on_files_picked(GObject *src, GAsyncResult *res, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    GListModel *files = gtk_file_dialog_open_multiple_finish(GTK_FILE_DIALOG(src), res, NULL);
    if (!files) return;
    guint n = g_list_model_get_n_items(files);
    for (guint i = 0; i < n; i++) {
        GFile *f = g_list_model_get_item(files, i);
        char *path = g_file_get_path(f);
        if (path) g_ptr_array_add(st->staged_paths, path);
        g_object_unref(f);
    }
    g_object_unref(files);
    update_staged_label(st);
}

static void on_pick_files_clicked(GtkButton *btn, gpointer user_data) {
    (void)btn;
    AppState *st = (AppState *)user_data;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    gtk_file_dialog_open_multiple(dlg, st->window, NULL, on_files_picked, st);
    g_object_unref(dlg);
}

static gboolean on_drop(GtkDropTarget *target, const GValue *value, double x, double y, gpointer user_data) {
    (void)target; (void)x; (void)y;
    AppState *st = (AppState *)user_data;
    if (G_VALUE_HOLDS(value, GDK_TYPE_FILE_LIST)) {
        GSList *list = g_value_get_boxed(value);
        for (GSList *l = list; l != NULL; l = l->next) {
            char *path = g_file_get_path(G_FILE(l->data));
            if (path) g_ptr_array_add(st->staged_paths, path);
        }
        update_staged_label(st);
        return TRUE;
    }
    return FALSE;
}

static gboolean on_window_close_request(GtkWindow *win, gpointer user_data) {
    (void)user_data;
    /* Keep Go daemon alive in background; hide window gracefully. */
    gtk_widget_set_visible(GTK_WIDGET(win), FALSE);
    return TRUE;
}

static void finish_quit(QuitContext *qc) {
    if (!qc || qc->done) return;
    qc->done = TRUE;
    if (qc->timeout_id) g_source_remove(qc->timeout_id);
    g_application_quit(G_APPLICATION(qc->st->app));
    g_free(qc);
}

static gboolean on_shutdown_timeout(gpointer user_data) {
    /* Do not leave the UI hanging if the daemon is already gone. */
    finish_quit((QuitContext *)user_data);
    return G_SOURCE_REMOVE;
}

static void on_shutdown_result(JsonNode *result, const char *err, gpointer user_data) {
    (void)result; (void)err;
    finish_quit((QuitContext *)user_data);
}

static void on_quit_clicked(GtkButton *btn, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    gtk_widget_set_sensitive(GTK_WIDGET(btn), FALSE);
    QuitContext *qc = g_new0(QuitContext, 1);
    qc->st = st;
    qc->timeout_id = g_timeout_add(1500, on_shutdown_timeout, qc);
    dropzone_ipc_call(st->ipc, "daemon.shutdown", NULL, on_shutdown_result, qc);
}

static void activate(GtkApplication *app, gpointer user_data) {
    AppState *st = (AppState *)user_data;
    if (st->window) {
        gtk_window_present(st->window);
        return;
    }

    st->app = ADW_APPLICATION(app);
    st->staged_paths = g_ptr_array_new_with_free_func(g_free);
    st->transfer_rows = g_hash_table_new_full(g_str_hash, g_str_equal, g_free, g_free);

    GtkWidget *win = adw_application_window_new(app);
    st->window = GTK_WINDOW(win);
    gtk_window_set_title(st->window, "DropZone");
    gtk_window_set_default_size(st->window, 760, 560);
    g_signal_connect(win, "close-request", G_CALLBACK(on_window_close_request), st);

    GtkWidget *toolbar_view = adw_toolbar_view_new();
    GtkWidget *header = adw_header_bar_new();
    st->stack = ADW_VIEW_STACK(adw_view_stack_new());

    GtkWidget *switcher = adw_view_switcher_title_new();
    adw_view_switcher_title_set_stack(ADW_VIEW_SWITCHER_TITLE(switcher), st->stack);
    adw_header_bar_set_title_widget(ADW_HEADER_BAR(header), switcher);

    GtkWidget *quit_btn = gtk_button_new_with_label("Quit Service");
    g_signal_connect(quit_btn, "clicked", G_CALLBACK(on_quit_clicked), st);
    adw_header_bar_pack_end(ADW_HEADER_BAR(header), quit_btn);
    adw_toolbar_view_add_top_bar(ADW_TOOLBAR_VIEW(toolbar_view), header);

    st->error_banner = ADW_BANNER(adw_banner_new(""));
    adw_toolbar_view_add_top_bar(ADW_TOOLBAR_VIEW(toolbar_view), GTK_WIDGET(st->error_banner));

    /* Nearby page */
    GtkWidget *nearby_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 16);
    gtk_widget_set_margin_top(nearby_box, 20);
    gtk_widget_set_margin_bottom(nearby_box, 20);
    gtk_widget_set_margin_start(nearby_box, 24);
    gtk_widget_set_margin_end(nearby_box, 24);

    GtkWidget *drop_card = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 12);
    gtk_widget_add_css_class(drop_card, "card");
    st->staged_label = GTK_LABEL(gtk_label_new("Drop files or folders here, or choose files to send."));
    gtk_widget_set_hexpand(GTK_WIDGET(st->staged_label), TRUE);
    gtk_label_set_xalign(st->staged_label, 0.0f);
    GtkWidget *pick_btn = gtk_button_new_with_label("Select Files");
    gtk_widget_add_css_class(pick_btn, "suggested-action");
    g_signal_connect(pick_btn, "clicked", G_CALLBACK(on_pick_files_clicked), st);
    gtk_box_append(GTK_BOX(drop_card), GTK_WIDGET(st->staged_label));
    gtk_box_append(GTK_BOX(drop_card), pick_btn);

    GtkDropTarget *dt = gtk_drop_target_new(GDK_TYPE_FILE_LIST, GDK_ACTION_COPY);
    g_signal_connect(dt, "drop", G_CALLBACK(on_drop), st);
    gtk_widget_add_controller(drop_card, GTK_EVENT_CONTROLLER(dt));

    st->devices_list = GTK_LIST_BOX(gtk_list_box_new());
    gtk_widget_add_css_class(GTK_WIDGET(st->devices_list), "boxed-list");
    gtk_box_append(GTK_BOX(nearby_box), drop_card);
    gtk_box_append(GTK_BOX(nearby_box), GTK_WIDGET(st->devices_list));

    adw_view_stack_add_titled_with_icon(st->stack, nearby_box, "nearby", "Nearby", "network-wireless-symbolic");

    st->transfers_list = GTK_LIST_BOX(gtk_list_box_new());
    gtk_widget_add_css_class(GTK_WIDGET(st->transfers_list), "boxed-list");
    adw_view_stack_add_titled_with_icon(st->stack, GTK_WIDGET(st->transfers_list), "transfers", "Transfers", "folder-download-symbolic");

    st->history_list = GTK_LIST_BOX(gtk_list_box_new());
    gtk_widget_add_css_class(GTK_WIDGET(st->history_list), "boxed-list");
    adw_view_stack_add_titled_with_icon(st->stack, GTK_WIDGET(st->history_list), "history", "History", "document-open-recent-symbolic");

    adw_toolbar_view_set_content(ADW_TOOLBAR_VIEW(toolbar_view), GTK_WIDGET(st->stack));
    adw_application_window_set_content(ADW_APPLICATION_WINDOW(win), toolbar_view);

    st->ipc = dropzone_ipc_new(on_ipc_notify, st);
    GError *err = NULL;
    if (!dropzone_ipc_connect(st->ipc, &err)) {
        adw_banner_set_title(st->error_banner, err ? err->message : "Unable to connect to dropzone-daemon");
        adw_banner_set_revealed(st->error_banner, TRUE);
        g_clear_error(&err);
    } else {
        refresh_devices(st);
        refresh_transfers(st);
    }

    gtk_window_present(st->window);
}

int main(int argc, char **argv) {
    AppState st = {0};
    AdwApplication *app = adw_application_new("com.dropzone.DropZone", G_APPLICATION_DEFAULT_FLAGS);
    g_signal_connect(app, "activate", G_CALLBACK(activate), &st);
    int status = g_application_run(G_APPLICATION(app), argc, argv);
    if (st.ipc) dropzone_ipc_free(st.ipc);
    if (st.staged_paths) g_ptr_array_free(st.staged_paths, TRUE);
    if (st.transfer_rows) g_hash_table_destroy(st.transfer_rows);
    g_object_unref(app);
    return status;
}
