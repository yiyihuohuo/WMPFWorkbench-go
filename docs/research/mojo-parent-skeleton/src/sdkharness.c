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
#include <unistd.h>
#include <sys/wait.h>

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
    if (missing) return 3;

    // ---- Stage 2: actually call the host API (fork-guarded) ----
    // prepare_named(const char* cfg_name, SizedParams* p) -> HostHandle*
    //   cfg is a C string (strlen'd), p is a 40-byte size-versioned struct whose
    //   bytes are copied verbatim into the handle (safe to zero except size).
    // named_channel_argument(HostHandle*) -> const char*
    typedef void* (*prepare_fn)(const char*, void*);
    typedef const char* (*chanarg_fn)(void*);
    typedef int (*isconn_fn)(void*);
    prepare_fn prepare_named = (prepare_fn)dlsym(h, "mojo_sdk_host_prepare_named");
    chanarg_fn chan_arg = (chanarg_fn)dlsym(h, "mojo_sdk_host_named_channel_argument");

    const char *cfg = (argc >= 3) ? argv[2] : "5A4RE8SF68.com.tencent.xinWeChat";
    fprintf(stderr, "[SDK] Stage 2: prepare_named(cfg=\"%s\") in child...\n", cfg);

    pid_t pid = fork();
    if (pid == 0) {
        struct { uint32_t size; uint8_t rest[36]; } params;
        memset(&params, 0, sizeof params);
        params.size = sizeof params; // 40
        void *handle = prepare_named(cfg, &params);
        fprintf(stderr, "[child] prepare_named -> handle=%p\n", handle);
        if (handle) {
            const char *arg = chan_arg(handle);
            fprintf(stderr, "[child] named_channel_argument -> %s\n", arg ? arg : "(null)");
        }
        _exit(handle ? 0 : 42);
    }
    int st = 0; waitpid(pid, &st, 0);
    if (WIFEXITED(st))
        fprintf(stderr, "[SDK] child exited code=%d\n", WEXITSTATUS(st));
    else if (WIFSIGNALED(st))
        fprintf(stderr, "[SDK] child crashed signal=%d\n", WTERMSIG(st));
    return 0;
}
