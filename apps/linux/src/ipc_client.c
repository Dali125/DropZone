#define _POSIX_C_SOURCE 200809L
#include "ipc_client.h"

#include <gio/gio.h>
#include <gio/gunixsocketaddress.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#define MAX_IPC_FRAME (4 * 1024 * 1024)

typedef struct {
    DropZoneResponseCb cb;
    gpointer data;
} PendingCall;

struct _DropZoneIpc {
    GSocketConnection *conn;
    GInputStream *in;
    GOutputStream *out;
    GMutex write_mu;
    GMutex pending_mu;
    GHashTable *pending;
    GThread *reader_thread;
    gboolean running;
    guint64 next_id;
    DropZoneNotifyCb notify_cb;
    gpointer user_data;
};

typedef struct {
    DropZoneIpc *ipc;
    char *method;
    JsonNode *params;
    DropZoneResponseCb cb;
    gpointer cb_data;
    JsonNode *result;
    char *err_msg;
    gboolean is_notify;
} MainDispatch;

static gboolean dispatch_on_main(gpointer user_data) {
    MainDispatch *d = (MainDispatch *)user_data;
    if (d->is_notify) {
        if (d->ipc->notify_cb) {
            d->ipc->notify_cb(d->method, d->params, d->ipc->user_data);
        }
        g_free(d->method);
        if (d->params) json_node_unref(d->params);
    } else {
        if (d->cb) {
            d->cb(d->result, d->err_msg, d->cb_data);
        }
        if (d->result) json_node_unref(d->result);
        g_free(d->err_msg);
    }
    g_free(d);
    return G_SOURCE_REMOVE;
}

static gboolean read_exact(GInputStream *in, guint8 *buf, gsize len) {
    gsize off = 0;
    while (off < len) {
        gssize n = g_input_stream_read(in, buf + off, len - off, NULL, NULL);
        if (n <= 0) return FALSE;
        off += (gsize)n;
    }
    return TRUE;
}

static gpointer reader_loop(gpointer data) {
    DropZoneIpc *ipc = (DropZoneIpc *)data;
    guint8 hdr[4];

    while (ipc->running) {
        if (!read_exact(ipc->in, hdr, 4)) break;
        guint32 len = ((guint32)hdr[0] << 24) | ((guint32)hdr[1] << 16) |
                      ((guint32)hdr[2] << 8) | (guint32)hdr[3];
        if (len == 0 || len > MAX_IPC_FRAME) break;

        char *buf = g_malloc(len + 1);
        if (!read_exact(ipc->in, (guint8 *)buf, len)) {
            g_free(buf);
            break;
        }
        buf[len] = '\0';

        JsonParser *parser = json_parser_new();
        if (json_parser_load_from_data(parser, buf, len, NULL)) {
            JsonNode *root = json_parser_get_root(parser);
            if (root && JSON_NODE_HOLDS_OBJECT(root)) {
                JsonObject *obj = json_node_get_object(root);
                if (json_object_has_member(obj, "id")) {
                    const char *id = json_object_get_string_member(obj, "id");
                    g_mutex_lock(&ipc->pending_mu);
                    PendingCall *pc = g_hash_table_lookup(ipc->pending, id);
                    if (pc) g_hash_table_steal(ipc->pending, id);
                    g_mutex_unlock(&ipc->pending_mu);

                    if (pc) {
                        MainDispatch *d = g_new0(MainDispatch, 1);
                        d->ipc = ipc;
                        d->cb = pc->cb;
                        d->cb_data = pc->data;
                        if (json_object_has_member(obj, "error") &&
                            JSON_NODE_HOLDS_OBJECT(json_object_get_member(obj, "error"))) {
                            JsonObject *errObj = json_object_get_object_member(obj, "error");
                            d->err_msg = g_strdup(json_object_get_string_member_with_default(errObj, "message", "IPC error"));
                        } else if (json_object_has_member(obj, "result")) {
                            d->result = json_node_ref(json_object_get_member(obj, "result"));
                        }
                        g_idle_add(dispatch_on_main, d);
                        g_free(pc);
                    }
                } else if (json_object_has_member(obj, "method")) {
                    MainDispatch *d = g_new0(MainDispatch, 1);
                    d->ipc = ipc;
                    d->is_notify = TRUE;
                    d->method = g_strdup(json_object_get_string_member(obj, "method"));
                    if (json_object_has_member(obj, "params")) {
                        d->params = json_node_ref(json_object_get_member(obj, "params"));
                    }
                    g_idle_add(dispatch_on_main, d);
                }
            }
        }
        g_object_unref(parser);
        g_free(buf);
    }
    ipc->running = FALSE;
    return NULL;
}

DropZoneIpc *dropzone_ipc_new(DropZoneNotifyCb notify_cb, gpointer user_data) {
    DropZoneIpc *ipc = g_new0(DropZoneIpc, 1);
    g_mutex_init(&ipc->write_mu);
    g_mutex_init(&ipc->pending_mu);
    ipc->pending = g_hash_table_new_full(g_str_hash, g_str_equal, g_free, g_free);
    ipc->notify_cb = notify_cb;
    ipc->user_data = user_data;
    return ipc;
}

void dropzone_ipc_free(DropZoneIpc *ipc) {
    if (!ipc) return;
    ipc->running = FALSE;
    if (ipc->conn) {
        g_io_stream_close(G_IO_STREAM(ipc->conn), NULL, NULL);
        g_object_unref(ipc->conn);
    }
    if (ipc->reader_thread) {
        g_thread_join(ipc->reader_thread);
    }
    g_hash_table_destroy(ipc->pending);
    g_mutex_clear(&ipc->write_mu);
    g_mutex_clear(&ipc->pending_mu);
    g_free(ipc);
}

static char *resolve_runtime_dir(void) {
    const char *xdg = g_getenv("XDG_RUNTIME_DIR");
    if (xdg && *xdg) return g_build_filename(xdg, "dropzone", NULL);
    return g_strdup_printf("/tmp/dropzone-%d", (int)getuid());
}

gboolean dropzone_ipc_connect(DropZoneIpc *ipc, GError **error) {
    g_autofree char *rdir = resolve_runtime_dir();
    g_autofree char *sock_path = g_build_filename(rdir, "daemon.sock", NULL);
    g_autofree char *tok_path = g_build_filename(rdir, "ipc.token", NULL);

    if (!g_file_test(sock_path, G_FILE_TEST_EXISTS)) {
        const char *argv[] = {"dropzone-daemon", NULL};
        g_spawn_async(NULL, (char **)argv, NULL, G_SPAWN_SEARCH_PATH, NULL, NULL, NULL, NULL);
        for (int i = 0; i < 20 && !g_file_test(sock_path, G_FILE_TEST_EXISTS); i++) {
            g_usleep(150000);
        }
    }

    GSocketClient *client = g_socket_client_new();
    GSocketAddress *addr = g_unix_socket_address_new(sock_path);
    ipc->conn = g_socket_client_connect(client, G_SOCKET_CONNECTABLE(addr), NULL, error);
    g_object_unref(addr);
    g_object_unref(client);
    if (!ipc->conn) return FALSE;

    ipc->in = g_io_stream_get_input_stream(G_IO_STREAM(ipc->conn));
    ipc->out = g_io_stream_get_output_stream(G_IO_STREAM(ipc->conn));
    ipc->running = TRUE;
    ipc->reader_thread = g_thread_new("dropzone-ipc-reader", reader_loop, ipc);

    g_autofree char *token = NULL;
    gsize tok_len = 0;
    if (!g_file_get_contents(tok_path, &token, &tok_len, error)) {
        return FALSE;
    }
    g_strstrip(token);

    JsonBuilder *b = json_builder_new();
    json_builder_begin_object(b);
    json_builder_set_member_name(b, "token");
    json_builder_add_string_value(b, token);
    json_builder_set_member_name(b, "client_name");
    json_builder_add_string_value(b, "dropzone-gtk4");
    json_builder_set_member_name(b, "ipc_version");
    json_builder_add_int_value(b, 1);
    json_builder_end_object(b);

    dropzone_ipc_call(ipc, "auth.hello", b, NULL, NULL);
    g_object_unref(b);
    return TRUE;
}

void dropzone_ipc_call(DropZoneIpc *ipc,
                       const char *method,
                       JsonBuilder *params_builder,
                       DropZoneResponseCb cb,
                       gpointer cb_data) {
    if (!ipc || !ipc->out) return;

    char *id = g_strdup_printf("gtk-%llu", (unsigned long long)++ipc->next_id);
    if (cb) {
        PendingCall *pc = g_new0(PendingCall, 1);
        pc->cb = cb;
        pc->data = cb_data;
        g_mutex_lock(&ipc->pending_mu);
        g_hash_table_insert(ipc->pending, g_strdup(id), pc);
        g_mutex_unlock(&ipc->pending_mu);
    }

    JsonBuilder *root = json_builder_new();
    json_builder_begin_object(root);
    json_builder_set_member_name(root, "jsonrpc");
    json_builder_add_string_value(root, "2.0");
    json_builder_set_member_name(root, "id");
    json_builder_add_string_value(root, id);
    json_builder_set_member_name(root, "method");
    json_builder_add_string_value(root, method);
    json_builder_set_member_name(root, "params");
    if (params_builder) {
        json_builder_add_value(root, json_builder_get_root(params_builder));
    } else {
        json_builder_begin_object(root);
        json_builder_end_object(root);
    }
    json_builder_end_object(root);

    JsonGenerator *gen = json_generator_new();
    JsonNode *root_node = json_builder_get_root(root);
    json_generator_set_root(gen, root_node);
    gsize len = 0;
    char *json_str = json_generator_to_data(gen, &len);

    guint8 hdr[4] = {
        (guint8)((len >> 24) & 0xFF),
        (guint8)((len >> 16) & 0xFF),
        (guint8)((len >> 8) & 0xFF),
        (guint8)(len & 0xFF)
    };

    g_mutex_lock(&ipc->write_mu);
    g_output_stream_write_all(ipc->out, hdr, 4, NULL, NULL, NULL);
    g_output_stream_write_all(ipc->out, json_str, len, NULL, NULL, NULL);
    g_output_stream_flush(ipc->out, NULL, NULL);
    g_mutex_unlock(&ipc->write_mu);

    g_free(json_str);
    json_node_unref(root_node);
    g_object_unref(gen);
    g_object_unref(root);
    g_free(id);
}
