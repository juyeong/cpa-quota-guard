#ifndef QUOTA_GUARD_ABI_H
#define QUOTA_GUARD_ABI_H

/* CLIProxyAPI v8.1.24: internal/pluginhost/loader_unix.go. */
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>

typedef struct {
    void *ptr;
    size_t len;
} cliproxy_buffer;

typedef struct {
    uint32_t abi_version;
    void *host_ctx;
    int (*call)(void *, const char *, const uint8_t *, size_t, cliproxy_buffer *);
    void (*free_buffer)(void *, size_t);
} cliproxy_host_api;

typedef struct {
    uint32_t abi_version;
    int (*call)(const char *, const uint8_t *, size_t, cliproxy_buffer *);
    void (*free_buffer)(void *, size_t);
    void (*shutdown)(void);
} cliproxy_plugin_api;

extern int quotaGuardCall(char *, uint8_t *, size_t, cliproxy_buffer *);
extern void quotaGuardFree(void *, size_t);
extern void quotaGuardShutdown(void);

/* cgo exports mutable pointers; the ABI passes buffers that must not be modified. */
static inline int quota_guard_call(const char *method, const uint8_t *request,
                                  size_t request_len, cliproxy_buffer *response) {
    return quotaGuardCall((char *)method, (uint8_t *)request, request_len, response);
}

static inline void quota_guard_init_api(cliproxy_plugin_api *plugin, uint32_t abi_version) {
    plugin->abi_version = abi_version;
    plugin->call = quota_guard_call;
    plugin->free_buffer = quotaGuardFree;
    plugin->shutdown = quotaGuardShutdown;
}

static inline int quota_guard_host_call(const cliproxy_host_api *host, const char *method,
                                      const uint8_t *request, size_t request_len,
                                      cliproxy_buffer *response) {
    return host->call(host->host_ctx, method, request, request_len, response);
}

static inline void quota_guard_host_free(const cliproxy_host_api *host, cliproxy_buffer response) {
    host->free_buffer(response.ptr, response.len);
}

#endif
