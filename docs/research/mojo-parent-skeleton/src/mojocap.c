// DYLD interposer (loaded only into our OWN harness, which loads libmojo_sdk - no
// injection into any other process). The SDK imports _write + _mach_msg_send for its
// mojo channel, so we hook write() (guarded against reentrancy) and mach_msg_send()
// to capture the EXACT ipcz bytes the real broker produces (e.g.
// ConnectFromBrokerToNonBroker), to replay over host.c's rendezvous transport.
#include <stdio.h>
#include <string.h>
#include <dlfcn.h>
#include <unistd.h>
#include <mach/mach.h>

static int g_logfd = -1;
static FILE *logf(void) {
    static FILE *f = NULL;
    if (!f) { f = fopen("/tmp/mojo_capture.txt", "a"); if (!f) f = stderr; else g_logfd = fileno(f); }
    return f;
}
__attribute__((constructor)) static void loaded(void) {
    fprintf(logf(), "[mojocap] LOADED pid=%d\n", getpid()); fflush(logf());
}
static void dump_bytes(const char *tag, int fd, const unsigned char *p, size_t n) {
    FILE *f = logf();
    fprintf(f, "\n[%s] fd=%d bytes=%zu\n  data:", tag, fd, n);
    for (size_t i = 0; i < n && i < 400; i++) fprintf(f, " %02x", p[i]);
    fprintf(f, "\n"); fflush(f);
}

static __thread int g_in = 0;
typedef long (*write_fn)(int, const void *, unsigned long);
long my_write(int fd, const void *buf, unsigned long n) {
    static write_fn real = NULL; if (!real) real = (write_fn)dlsym(RTLD_NEXT, "write");
    if (!g_in && fd > 2 && fd != g_logfd && n >= 12 && n < 200000) {
        g_in = 1; dump_bytes("WRITE", fd, (const unsigned char *)buf, (size_t)n); g_in = 0;
    }
    return real(fd, buf, n);
}

typedef mach_msg_return_t (*mms_fn)(mach_msg_header_t *);
mach_msg_return_t my_mach_msg_send(mach_msg_header_t *msg) {
    static mms_fn real = NULL; if (!real) real = (mms_fn)dlsym(RTLD_NEXT, "mach_msg_send");
    if (!g_in && msg) {
        int cx = (msg->msgh_bits & MACH_MSGH_BITS_COMPLEX) ? 1 : 0;
        if (cx || msg->msgh_id != 0) {            // skip libdispatch id=0 noise
            g_in = 1;
            FILE *f = logf();
            fprintf(f, "\n[MACHSEND] id=0x%x size=%u complex=%d\n  data:",
                    msg->msgh_id, msg->msgh_size, cx);
            unsigned char *p = (unsigned char *)msg;
            for (unsigned i = 0; i < msg->msgh_size && i < 400; i++) fprintf(f, " %02x", p[i]);
            fprintf(f, "\n"); fflush(f);
            g_in = 0;
        }
    }
    return real(msg);
}

__attribute__((used)) static struct { const void *replace; const void *replacee; }
interposers[] __attribute__((section("__DATA,__interpose"))) = {
    { (const void *)&my_write,         (const void *)&write },
    { (const void *)&my_mach_msg_send, (const void *)&mach_msg_send },
};
