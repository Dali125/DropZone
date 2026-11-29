#ifndef DROPZONE_IPC_CLIENT_H
#define DROPZONE_IPC_CLIENT_H

#include <glib.h>
#include <json-glib/json-glib.h>

typedef void (*DropZoneNotifyCb)(const char *method, JsonNode *params, gpointer user_data);
typedef void (*DropZoneResponseCb)(JsonNode *result, const char *error_msg, gpointer user_data);

typedef struct _DropZoneIpc DropZoneIpc;

DropZoneIpc *dropzone_ipc_new(DropZoneNotifyCb notify_cb, gpointer user_data);
void dropzone_ipc_free(DropZoneIpc *ipc);

gboolean dropzone_ipc_connect(DropZoneIpc *ipc, GError **error);
void dropzone_ipc_call(DropZoneIpc *ipc,
                       const char *method,
                       JsonBuilder *params_builder,
                       DropZoneResponseCb cb,
                       gpointer cb_data);

#endif
