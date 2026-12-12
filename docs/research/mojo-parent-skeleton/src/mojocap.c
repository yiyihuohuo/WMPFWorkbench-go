// DYLD interposer: capture mojo channel_mac messages (msgh_id 'MOJO'=0x4d4f4a4f)
// that libmojo_sdk sends/receives, so we can read the EXACT ipcz MemV2 bytes the
// real broker produces (e.g. ConnectFromBrokerToNonBroker) and replay them over
// host.c's proven rendezvous transport. Loaded via DYLD_INSERT_LIBRARIES into our
// OWN harness process (which loads the SDK) - no injection into any other process.
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <dlfcn.h>
#include <mach/mach.h>

static FILE *logf(void) {
    static FILE *f = NULL;
    if (!f) { f = fopen("/tmp/mojo_capture.txt", "a"); if (!f) f = stderr; }
    return f;
}

static void dump_mojo(const char *dir, mach_msg_header_t *msg, mach_msg_size_t size) {
    FILE *f = logf();
    int complex = (msg->msgh_bits & MACH_MSGH_BITS_COMPLEX) ? 1 : 0;
    fprintf(f, "\n[MOJOCAP %s] id=0x%x size=%u complex=%d remote=0x%x local=0x%x\n",
            dir, msg->msgh_id, size, complex, msg->msgh_remote_port, msg->msgh_local_port);
    // Walk past header (+ body + descriptors if complex) to the channel_mac payload.
    uint8_t *p = (uint8_t *)(msg + 1);
    uint8_t *end = (uint8_t *)msg + size;
    if (complex) {
        mach_msg_body_t *b = (mach_msg_body_t *)p;
        unsigned nd = b->msgh_descriptor_count;
        fprintf(f, "  descriptor_count=%u\n", nd);
        p += sizeof(mach_msg_body_t) + nd * sizeof(mach_msg_port_descriptor_t);
    }
    size_t n = (size_t)(end - p);
    fprintf(f, "  payload(%zuB):", n);
    for (size_t i = 0; i < n && i < 256; i++) fprintf(f, " %02x", p[i]);
    fprintf(f, "\n");
    fflush(f);
}

typedef mach_msg_return_t (*mach_msg_fn)(mach_msg_header_t *, mach_msg_option_t,
    mach_msg_size_t, mach_msg_size_t, mach_port_name_t, mach_msg_timeout_t, mach_port_name_t);

mach_msg_return_t my_mach_msg(mach_msg_header_t *msg, mach_msg_option_t option,
    mach_msg_size_t send_size, mach_msg_size_t rcv_size, mach_port_name_t rcv_name,
    mach_msg_timeout_t timeout, mach_port_name_t notify) {
    static mach_msg_fn real = NULL;
    if (!real) real = (mach_msg_fn)dlsym(RTLD_NEXT, "mach_msg");
    if ((option & MACH_SEND_MSG) && msg && msg->msgh_id == 0x4d4f4a4f)
        dump_mojo("SEND", msg, send_size);
    mach_msg_return_t r = real(msg, option, send_size, rcv_size, rcv_name, timeout, notify);
    if ((option & MACH_RCV_MSG) && r == MACH_MSG_SUCCESS && msg && msg->msgh_id == 0x4d4f4a4f)
        dump_mojo("RECV", msg, msg->msgh_size);
    return r;
}

typedef mach_msg_return_t (*mach_msg_send_fn)(mach_msg_header_t *);
mach_msg_return_t my_mach_msg_send(mach_msg_header_t *msg) {
    static mach_msg_send_fn real = NULL;
    if (!real) real = (mach_msg_send_fn)dlsym(RTLD_NEXT, "mach_msg_send");
    if (msg && msg->msgh_id == 0x4d4f4a4f) dump_mojo("SEND2", msg, msg->msgh_size);
    return real(msg);
}

__attribute__((used)) static struct { const void *replace; const void *replacee; }
interposers[] __attribute__((section("__DATA,__interpose"))) = {
    { (const void *)&my_mach_msg,      (const void *)&mach_msg },
    { (const void *)&my_mach_msg_send, (const void *)&mach_msg_send },
};
