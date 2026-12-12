// mojo-parent skeleton (step 0 of launch): spawn the re-signed full-bundle
// WeChatAppEx SUSPENDED, register the Chromium MachPortRendezvous bootstrap
// service under the child's pid, resume it, and observe whether the child's
// bootstrap_look_up now succeeds. This proves the transport-registration step
// before the real rendezvous reply + mojo invitation are implemented.
//
// Usage: host <path-to-WeChatAppEx-executable> <wmpf_root_dir>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <signal.h>
#include <spawn.h>
#include <mach/mach.h>
#include <servers/bootstrap.h>
#include <sys/wait.h>

extern char **environ;

// bootstrap_register (deprecated) is declared by <servers/bootstrap.h>.
static const char *TEAM_BUNDLE = "5A4RE8SF68.com.tencent.xinWeChat";

int main(int argc, char **argv) {
    if (argc < 3) { fprintf(stderr, "usage: %s <WeChatAppEx exe> <wmpf_root_dir>\n", argv[0]); return 2; }
    const char *exe = argv[1];
    const char *root = argv[2];

    // 1) Create a receive right to serve as the rendezvous server port.
    mach_port_t server_port = MACH_PORT_NULL;
    kern_return_t kr = mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &server_port);
    fprintf(stderr, "[HOST] mach_port_allocate -> kr=%d port=0x%x\n", kr, server_port);
    if (kr != KERN_SUCCESS) return 1;
    kr = mach_port_insert_right(mach_task_self(), server_port, server_port, MACH_MSG_TYPE_MAKE_SEND);
    fprintf(stderr, "[HOST] insert_send_right -> kr=%d\n", kr);

    // 2) posix_spawn the child SUSPENDED so we can register the name under its pid
    //    before it runs far enough to look the service up.
    posix_spawnattr_t attr;
    posix_spawnattr_init(&attr);
    posix_spawnattr_setflags(&attr, POSIX_SPAWN_START_SUSPENDED);

    char handle_arg[64];
    // The mojo platform-channel-handle value for mac is delivered via the
    // rendezvous, not this number; pass a placeholder for now.
    snprintf(handle_arg, sizeof handle_arg, "--mojo-platform-channel-handle=%d", 3);
    char root_arg[1024];
    snprintf(root_arg, sizeof root_arg, "--wmpf_root_dir=%s", root);

    char *child_argv[] = {
        (char*)exe,
        (char*)"--log-level=2",
        (char*)"--product-id=1002",
        (char*)"--instance-index=0",
        (char*)"--bundle-id=5A4RE8SF68.com.tencent.xinWeChat",
        root_arg,
        handle_arg,
        NULL
    };

    // 3) Register the rendezvous service name. Empirically the child looks the
    //    server up by its PARENT's pid (getppid()), not its own, so we register
    //    under our own pid and may register before spawning.
    char name[256];
    snprintf(name, sizeof name, "%s.MachPortRendezvousServer.%d", TEAM_BUNDLE, getpid());
    fprintf(stderr, "[HOST] host pid=%d; registering bootstrap name: %s\n", getpid(), name);
    kr = bootstrap_check_in(bootstrap_port, name, &server_port);
    fprintf(stderr, "[HOST] bootstrap_check_in -> kr=%d (%s)\n", kr,
            kr == KERN_SUCCESS ? "OK" : "fail");

    pid_t pid = 0;
    int rc = posix_spawn(&pid, exe, NULL, &attr, child_argv, environ);
    if (rc != 0) { fprintf(stderr, "[HOST] posix_spawn failed rc=%d\n", rc); return 1; }
    fprintf(stderr, "[HOST] spawned SUSPENDED pid=%d\n", pid);

    // 4) Resume the child; it will look up our server and send a rendezvous
    //    request to server_port. Receive it and dump the raw message so we can
    //    learn this engine's MachPortRendezvous request format (next step is to
    //    reply with the (key -> mojo channel port) set).
    fprintf(stderr, "[HOST] resuming child\n");
    kill(pid, SIGCONT);

    struct {
        mach_msg_header_t hdr;
        mach_msg_body_t body;
        uint8_t payload[4096];
    } msg;
    memset(&msg, 0, sizeof msg);
    kr = mach_msg(&msg.hdr, MACH_RCV_MSG | MACH_RCV_TIMEOUT, 0, sizeof msg,
                  server_port, 5000 /*ms*/, MACH_PORT_NULL);
    fprintf(stderr, "[HOST] mach_msg recv -> kr=%d\n", kr);
    if (kr == KERN_SUCCESS) {
        fprintf(stderr, "[HOST] REQUEST: msgh_id=%d bits=0x%x size=%u local=0x%x remote=0x%x\n",
                msg.hdr.msgh_id, msg.hdr.msgh_bits, msg.hdr.msgh_size,
                msg.hdr.msgh_local_port, msg.hdr.msgh_remote_port);
        mach_msg_size_t n = msg.hdr.msgh_size > sizeof(mach_msg_header_t)
            ? msg.hdr.msgh_size - sizeof(mach_msg_header_t) : 0;
        fprintf(stderr, "[HOST] body+payload bytes=%u complex=%d\n", n,
                (msg.hdr.msgh_bits & MACH_MSGH_BITS_COMPLEX) ? 1 : 0);
        uint8_t *raw = (uint8_t *)&msg.body;
        fprintf(stderr, "[HOST] hexdump:");
        for (unsigned i = 0; i < n && i < 64; i++) fprintf(stderr, " %02x", raw[i]);
        fprintf(stderr, "\n");
    }

    kill(pid, SIGKILL);
    int st; waitpid(pid, &st, 0);
    fprintf(stderr, "[HOST] child reaped status=0x%x\n", st);
    return 0;
}
