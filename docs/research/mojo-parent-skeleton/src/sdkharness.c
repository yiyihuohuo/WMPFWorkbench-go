// sdkharness.c — dlopen libmojo_sdk.dylib and drive the host C ABI.
// Stage 1: load the library and resolve every mojo_sdk_* symbol, proving the
// SDK is usable stand-alone. Later stages will actually call the host API.
//
// Build:  clang -o sdkharness src/sdkharness.c
// Run:    ./sdkharness /path/to/WeChatAppEx.app
#include <dlfcn.h>
#include <stdio.h>
#include <string.h>
#include <stdint.h>
#include <stdlib.h>

static const char *kSyms[] = {
    "mojo_sdk_runtime_connect",
    "mojo_sdk_runtime_is_connected",
    "mojo_sdk_runtime_send_event",
    "mojo_sdk_runtime_send_event_v2",
    "mojo_sdk_runtime_shutdown",
    "mojo_sdk_host_prepare_named",
    "mojo_sdk_host_named_channel_argument",
    "mojo_sdk_host_connect_named",
    "mojo_sdk_host_is_connected",
    "mojo_sdk_host_launch",
    "mojo_sdk_host_request",
    "mojo_sdk_host_request_v2",
    "mojo_sdk_host_shutdown",
    "mojo_sdk_platform_handle_init",
    "mojo_sdk_platform_handle_close",
    "mojo_sdk_platform_handle_release",
    "mojo_sdk_received_message_take_handle",
    "mojo_sdk_received_message_free",
    "mojo_sdk_general_reply_free",
    "mojo_sdk_general_reply_v2_free",
};

int main(int argc, char **argv) {
    if (argc < 2) { fprintf(stderr, "usage: %s /path/to/WeChatAppEx.app\n", argv[0]); return 2; }
    char path[4096];
    snprintf(path, sizeof path, "%s/Contents/Frameworks/libmojo_sdk.dylib", argv[1]);

    void *h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (!h) { fprintf(stderr, "[SDK] dlopen failed: %s\n", dlerror()); return 1; }
    fprintf(stderr, "[SDK] dlopen OK: %s\n", path);

    int missing = 0;
    for (size_t i = 0; i < sizeof(kSyms)/sizeof(kSyms[0]); i++) {
        void *p = dlsym(h, kSyms[i]);
        fprintf(stderr, "  %-40s %s\n", kSyms[i], p ? "resolved" : "MISSING");
        if (!p) missing++;
    }
    fprintf(stderr, "[SDK] %zu symbols, %d missing\n",
            sizeof(kSyms)/sizeof(kSyms[0]), missing);
    return missing ? 3 : 0;
}
