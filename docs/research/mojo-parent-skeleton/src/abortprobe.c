// Runtime probe: log what WeChatAppEx/libappextld queries (env vars, file opens,
// mach bootstrap lookups) before its pre-mojo abort, to learn where the required
// "EarlyLoadIpc init" input comes from. Injected via DYLD_INSERT_LIBRARIES into
// the ad-hoc re-signed copy (disable-library-validation lets this unsigned dylib load).
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <execinfo.h>

static void logline(const char *s) { fprintf(stderr, "[PROBE] %s\n", s); fflush(stderr); }

// ---- getenv ----
char *my_getenv(const char *name) {
    char *r = getenv(name);
    fprintf(stderr, "[PROBE] getenv(%s) = %s\n", name ? name : "(null)", r ? r : "(nil)");
    fflush(stderr);
    return r;
}

// ---- open / open$NOCANCEL ----
extern int open(const char *, int, ...);
int my_open(const char *path, int flags, ...) {
    fprintf(stderr, "[PROBE] open(%s, 0x%x)\n", path ? path : "(null)", flags);
    fflush(stderr);
    // we cannot easily forward varargs mode; most opens here are read-only probes
    return open(path, flags);
}

// ---- abort: dump backtrace then die ----
void my_abort(void) {
    void *bt[64]; int n = backtrace(bt, 64);
    logline("==== abort reached ====");
    backtrace_symbols_fd(bt, n, STDERR_FILENO);
    _exit(42);
}

__attribute__((used)) static struct { const void *r; const void *o; }
interposers[] __attribute__((section("__DATA,__interpose"))) = {
    { (const void*)(unsigned long)&my_getenv, (const void*)(unsigned long)&getenv },
    { (const void*)(unsigned long)&my_open,   (const void*)(unsigned long)&open   },
    { (const void*)(unsigned long)&my_abort,  (const void*)(unsigned long)&abort  },
};
