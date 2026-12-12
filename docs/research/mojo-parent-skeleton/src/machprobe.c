// mach/bootstrap probe: injected into the child WeChatAppEx to discover how it
// obtains its mojo PlatformChannel on macOS (bootstrap service name / check-in /
// how --mojo-platform-channel-handle is used). This tells the parent skeleton
// exactly what mach rendezvous to provide. Logs then lets calls proceed.
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <mach/mach.h>
#include <servers/bootstrap.h>

static void L(const char *fmt, ...) {
    va_list ap; va_start(ap, fmt);
    fprintf(stderr, "[MACH] "); vfprintf(stderr, fmt, ap); fprintf(stderr, "\n");
    fflush(stderr); va_end(ap);
}

// bootstrap_look_up2 is what Chromium NamedPlatformChannel uses to find a service.
extern kern_return_t bootstrap_look_up2(mach_port_t, const char *, mach_port_t *, pid_t, uint64_t);
kern_return_t my_bootstrap_look_up2(mach_port_t bp, const char *name, mach_port_t *sp, pid_t pid, uint64_t flags) {
    kern_return_t kr = bootstrap_look_up2(bp, name, sp, pid, flags);
    L("bootstrap_look_up2(name=%s, pid=%d, flags=0x%llx) -> kr=%d port=0x%x",
      name ? name : "(null)", pid, (unsigned long long)flags, kr, sp ? *sp : 0);
    return kr;
}

extern kern_return_t bootstrap_look_up(mach_port_t, const char *, mach_port_t *);
kern_return_t my_bootstrap_look_up(mach_port_t bp, const char *name, mach_port_t *sp) {
    kern_return_t kr = bootstrap_look_up(bp, name, sp);
    L("bootstrap_look_up(name=%s) -> kr=%d port=0x%x", name ? name : "(null)", kr, sp ? *sp : 0);
    return kr;
}

extern kern_return_t bootstrap_check_in(mach_port_t, const char *, mach_port_t *);
kern_return_t my_bootstrap_check_in(mach_port_t bp, const char *name, mach_port_t *sp) {
    kern_return_t kr = bootstrap_check_in(bp, name, sp);
    L("bootstrap_check_in(name=%s) -> kr=%d port=0x%x", name ? name : "(null)", kr, sp ? *sp : 0);
    return kr;
}

// Chromium MachPortRendezvousClient uses task_get_special_port / a bootstrap
// subset, and reads the rendezvous via a mach_msg to the parent-registered port.
extern kern_return_t task_get_special_port(task_t, int, mach_port_t *);
kern_return_t my_task_get_special_port(task_t t, int which, mach_port_t *p) {
    kern_return_t kr = task_get_special_port(t, which, p);
    L("task_get_special_port(which=%d) -> kr=%d port=0x%x", which, kr, p ? *p : 0);
    return kr;
}

__attribute__((used)) static struct { const void *r; const void *o; }
interposers[] __attribute__((section("__DATA,__interpose"))) = {
    { (const void*)(unsigned long)&my_bootstrap_look_up2,   (const void*)(unsigned long)&bootstrap_look_up2 },
    { (const void*)(unsigned long)&my_bootstrap_look_up,    (const void*)(unsigned long)&bootstrap_look_up },
    { (const void*)(unsigned long)&my_bootstrap_check_in,   (const void*)(unsigned long)&bootstrap_check_in },
    { (const void*)(unsigned long)&my_task_get_special_port,(const void*)(unsigned long)&task_get_special_port },
};

__attribute__((constructor))
static void probe_init(void) {
    fprintf(stderr, "[MACH] LOADED in pid=%d ppid=%d\n", getpid(), getppid());
    fflush(stderr);
}
