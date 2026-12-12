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
#include <signal.h>
static void alrm(int x){(void)x; fprintf(stderr,"[SDK] connect_named ALARM (blocked >12s)\n"); _exit(99);}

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
    typedef void* (*prepare_fn)(const char*, void*);
    typedef const char* (*chanarg_fn)(void*);
    typedef int (*isconn_fn)(void*);
    typedef int (*connect_fn)(void*);
    prepare_fn prepare_named = (prepare_fn)dlsym(h, "mojo_sdk_host_prepare_named");
    chanarg_fn chan_arg = (chanarg_fn)dlsym(h, "mojo_sdk_host_named_channel_argument");
    isconn_fn is_connected = (isconn_fn)dlsym(h, "mojo_sdk_host_is_connected");
    connect_fn connect_named = (connect_fn)dlsym(h, "mojo_sdk_host_connect_named");

    // ---- Stage 4: host_launch (self-spawning rendezvous launcher) ----
    typedef void* (*launch_fn)(const char*, void*);
    launch_fn host_launch = (launch_fn)dlsym(h, "mojo_sdk_host_launch");
    char enginePath0[4096];
    snprintf(enginePath0, sizeof enginePath0, "%s/Contents/MacOS/WeChatAppEx", argv[1]);
    // Let any SDK-spawned child inherit the bootstrap tracer.
    setenv("DYLD_INSERT_LIBRARIES",
           "/private/tmp/claude-501/s/326424324263/scratchpad/mojo-parent/machprobe.dylib", 1);
    if (getenv("USE_LAUNCH")) {
        struct { uint32_t size; uint8_t rest[36]; } lp; memset(&lp,0,sizeof lp); lp.size=sizeof lp;
        const char *lcfg = (argc >= 3) ? argv[2] : enginePath0;
        fprintf(stderr, "[SDK] Stage4: host_launch(cfg=\"%s\")...\n", lcfg);
        void *lh = host_launch(lcfg, &lp);
        fprintf(stderr, "[SDK] host_launch -> handle=%p\n", lh);
        for (int i = 0; i < 20 && lh; i++) {
            int ic = is_connected(lh);
            fprintf(stderr, "[SDK] t=%ds is_connected=%d\n", i/2, ic);
            if (ic) break;
            usleep(500000);
        }
        sleep(1);
        return 0;
    }

    const char *cfg = (argc >= 3) ? argv[2] : "5A4RE8SF68.com.tencent.xinWeChat";
    struct { uint32_t size; uint8_t rest[36]; } params;
    memset(&params, 0, sizeof params);
    params.size = sizeof params;
    void *handle = prepare_named(cfg, &params);
    fprintf(stderr, "[SDK] prepare_named -> handle=%p\n", handle);
    if (!handle) return 4;
    const char *arg = chan_arg(handle);
    fprintf(stderr, "[SDK] channel arg: %s\n", arg ? arg : "(null)");
    fprintf(stderr, "[SDK] is_connected (pre-spawn) = %d\n", is_connected(handle));

    // Spawn the engine with the named-pipe arg + minimal root args (the engine
    // booted stand-alone earlier with the full re-signed bundle).
    char enginePath[4096];
    snprintf(enginePath, sizeof enginePath, "%s/Contents/MacOS/WeChatAppEx", argv[1]);
    char tmpRoot[] = "/tmp/wmpf_root_XXXXXX"; mkdtemp(tmpRoot);
    char rootArg[4096]; snprintf(rootArg, sizeof rootArg, "--wmpf_root_dir=%s", tmpRoot);
    // Launch the engine as a genuine --type=utility NON-broker child so it connects
    // to the SDK's named channel (broker) and the SDK replies ConnectFromBrokerToNonBroker,
    // which mojocap.dylib captures.
    char *eargv[] = {
        enginePath,
        "--log-level=2", "--lang=en", "--product-id=1002",
        "--instance-index=0",
        "--bundle-id=5A4RE8SF68.com.tencent.xinWeChat",
        rootArg,
        "--disable-mojo-broker",
        "--type=utility",
        "--utility-sub-type=network.mojom.NetworkService",
        "--service-sandbox-type=none",
        (char*)arg,            // --mojo-named-platform-channel-pipe=...
        NULL,
    };
    pid_t epid = fork();
    if (epid == 0) {
        // Trace the engine's bootstrap activity: does it look up our named channel?
        setenv("DYLD_INSERT_LIBRARIES",
               "/private/tmp/claude-501/s/326424324263/scratchpad/mojo-parent/machprobe.dylib", 1);
        freopen("/tmp/engine_trace.txt", "w", stderr);
        execv(enginePath, eargv); _exit(127);
    }
    fprintf(stderr, "[SDK] spawned engine pid=%d with named pipe\n", epid);

    // Poll + retry connect_named, giving the engine time to start and look up the
    // bootstrap name. Each call alarm-bounded so a block is visible.
    signal(SIGALRM, alrm);
    for (int i = 0; i < 10; i++) {
        alarm(8);
        int rc = connect_named(handle);
        alarm(0);
        int ic = is_connected(handle);
        fprintf(stderr, "[SDK] try %d: connect_named -> %d; is_connected=%d\n", i, rc, ic);
        if (ic || rc == 0) break;
        usleep(500000);
    }
    kill(epid, SIGKILL); int st; waitpid(epid, &st, 0);
    fprintf(stderr, "[SDK] engine reaped status=0x%x\n", st);
    fprintf(stderr, "[SDK] --- engine bootstrap trace (grep mojo_sdk) ---\n");
    return 0;
}
