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
#include <mach/mach_vm.h>
#include <servers/bootstrap.h>
#include <sys/wait.h>
#include <stdint.h>

extern char **environ;

// bootstrap_register (deprecated) is declared by <servers/bootstrap.h>.
static const char *TEAM_BUNDLE = "5A4RE8SF68.com.tencent.xinWeChat";
// The engine's MachPortRendezvous server name prefix = the value of its --bundle-id
// argument (NOT the .app CFBundleIdentifier). Confirmed by tracing: with
// --bundle-id=5A4RE8SF68.com.tencent.xinWeChat the engine looks up
// 5A4RE8SF68.com.tencent.xinWeChat.MachPortRendezvousServer.<ppid>. So the rendezvous
// name must match --bundle-id. (The SDK path defaulted to com.tencent.flue.WeChatAppEx
// only because it spawned the engine WITHOUT a --bundle-id arg.)
static const char *RZV_BUNDLE = "5A4RE8SF68.com.tencent.xinWeChat";

// ---------------------------------------------------------------------------
// ipcz broker reply: ConnectFromBrokerToNonBroker (message_id=0).
// First calibrated attempt against the engine's MemV2 layout (see research doc
// 补二十二). We create a 128KiB NodeLinkMemory primary buffer, pass it as the one
// driver object (a shared-memory mach send right carried as a complex-message port
// descriptor), and serialize the ipcz message. Observe the engine's behaviour
// (advances / sends more / stays alive / spawns) to iterate the exact layout.
static uint8_t *g_nodelink_mem = NULL;   // kept mapped so we can watch engine writes
static size_t   g_nodelink_sz  = 0;

static int send_broker_connect(mach_port_t send_port) {
    kern_return_t kr;
    // 1) 128KiB NodeLinkMemory primary buffer.
    const mach_vm_size_t BUFSZ = 128 * 1024;
    mach_vm_address_t region = 0;
    kr = mach_vm_allocate(mach_task_self(), &region, BUFSZ, VM_FLAGS_ANYWHERE);
    if (kr != KERN_SUCCESS) { fprintf(stderr, "[HOST] vm_allocate buf -> kr=%d\n", kr); return -1; }
    uint8_t *mem = (uint8_t *)(uintptr_t)region;
    memset(mem, 0, BUFSZ);
    // NodeLinkMemory header (observed init): next_buffer_id=1@0, next_sublink_id=12@8.
    uint64_t next_buffer_id = 1, next_sublink_id = 12;
    memcpy(mem + 0, &next_buffer_id, 8);
    memcpy(mem + 8, &next_sublink_id, 8);
    // (BlockAllocator regions left zeroed for this first attempt.)
    g_nodelink_mem = mem; g_nodelink_sz = (size_t)BUFSZ;

    // 2) Memory entry (send right) the engine can map.
    mach_port_t mem_entry = MACH_PORT_NULL;
    memory_object_size_t entry_size = BUFSZ;
    kr = mach_make_memory_entry_64(mach_task_self(), &entry_size, region,
                                   VM_PROT_READ | VM_PROT_WRITE, &mem_entry, MACH_PORT_NULL);
    if (kr != KERN_SUCCESS) { fprintf(stderr, "[HOST] make_memory_entry -> kr=%d\n", kr); return -1; }
    fprintf(stderr, "[HOST] NodeLinkMemory 128KiB entry=0x%x size=%llu\n", mem_entry,
            (unsigned long long)entry_size);

    // 3) Serialize the ipcz Channel::Message.
    //   [IpczHeader 16][MessageHeader 24][params ...][ArrayHeader+DriverObjectData][BufferHeader 32]
    uint8_t cm[256]; memset(cm, 0, sizeof cm);
    // ipcz offsets are relative to the MessageHeader start (= cm+16; the 16B IpczHeader
    // is mojo's transport framing, not part of the ipcz message).
    size_t MH = 16;                      // MessageHeader starts here (cm-relative)
    size_t params_off = MH + 24;         // params struct right after the 24B MessageHeader
    uint8_t *p = cm + params_off;
    // ConnectFromBrokerToNonBroker params (upstream v0):
    //   StructHeader(8) + broker_name(16) + receiver_name(16) + protocol_version(4)
    //   + num_initial_portals(4) + buffer(4 = driver-object index) + padding(4) = 56
    uint32_t struct_size = 56;
    memcpy(p + 0, &struct_size, 4);      // StructHeader.size ; version/pad @+4 = 0
    uint64_t broker_hi = 0x1111111111111111ULL, broker_lo = 0x2222222222222222ULL;
    uint64_t recv_hi   = 0x3333333333333333ULL, recv_lo   = 0x4444444444444444ULL;
    memcpy(p + 8,  &broker_hi, 8); memcpy(p + 16, &broker_lo, 8);
    memcpy(p + 24, &recv_hi, 8);   memcpy(p + 32, &recv_lo, 8);
    uint32_t protocol_version = 8, num_initial_portals = 1, buffer_index = 0, pad0 = 0;
    memcpy(p + 40, &protocol_version, 4);
    memcpy(p + 44, &num_initial_portals, 4);
    memcpy(p + 48, &buffer_index, 4);    // index into driver_object_data_array
    memcpy(p + 52, &pad0, 4);
    size_t after_params = params_off + struct_size;

    // DriverObjectData array (pointed to by MessageHeader.driver_object_data_array):
    //   ArrayHeader{num_bytes, num_elements=1} + one DriverObjectData(8B).
    size_t doda_arr_off = after_params;
    uint32_t doda_num_bytes = 8 + 8; uint32_t doda_num_elems = 1;
    memcpy(cm + doda_arr_off + 0, &doda_num_bytes, 4);
    memcpy(cm + doda_arr_off + 4, &doda_num_elems, 4);
    size_t doda_entry_off = doda_arr_off + 8;
    size_t bufhdr_arr_off = doda_entry_off + 8;
    // DriverObjectData{u32 driver_data(offset from MsgHeader); u16 first_handle; u16 num_handles}
    uint32_t driver_data_off = (uint32_t)(bufhdr_arr_off - MH);
    uint16_t first_handle = 0, num_handles_dod = 1;
    memcpy(cm + doda_entry_off + 0, &driver_data_off, 4);
    memcpy(cm + doda_entry_off + 4, &first_handle, 2);
    memcpy(cm + doda_entry_off + 6, &num_handles_dod, 2);
    // driver's serialized bytes: ArrayHeader{num_bytes=8+32, elems=32} + SharedBuffer state(32B).
    uint32_t bh_arr_bytes = 8 + 32; uint32_t bh_elems = 32;
    memcpy(cm + bufhdr_arr_off + 0, &bh_arr_bytes, 4);
    memcpy(cm + bufhdr_arr_off + 4, &bh_elems, 4);
    size_t bufhdr_off = bufhdr_arr_off + 8;
    uint64_t bh_bufbytes = (uint64_t)BUFSZ; memcpy(cm + bufhdr_off + 0, &bh_bufbytes, 8);
    uint32_t bh_access = 0; memcpy(cm + bufhdr_off + 24, &bh_access, 4);  // read-write
    size_t cm_end = bufhdr_off + 32;

    // MessageHeader @cm+16
    uint8_t *mh = cm + MH;
    mh[0] = 24; mh[1] = 0; mh[2] = 0;                 // size, version, message_id=0
    uint32_t doda = (uint32_t)(doda_arr_off - MH);    // offset (from MsgHeader) to DODarray
    memcpy(mh + 16, &doda, 4);
    // IpczHeader @cm+0
    uint16_t ih_size = 16, ih_nh = 1; uint32_t ih_nb = (uint32_t)cm_end;
    memcpy(cm + 0, &ih_size, 2); memcpy(cm + 2, &ih_nh, 2); memcpy(cm + 4, &ih_nb, 4);
    // v2 timestamp @cm+8 left 0.

    // 4) Mach complex message: header + body{desc_count=1} + port descriptor +
    //    u64 data_num_bytes + Channel::Message.
    size_t body_off = sizeof(mach_msg_header_t);
    size_t desc_off = body_off + sizeof(mach_msg_body_t);
    size_t len_off  = desc_off + sizeof(mach_msg_port_descriptor_t);
    size_t data_off = len_off + sizeof(uint64_t);
    size_t msgsz = (data_off + cm_end + 3) & ~((size_t)3);
    uint8_t *mbuf = calloc(1, msgsz);
    mach_msg_header_t *h = (mach_msg_header_t *)mbuf;
    h->msgh_bits = MACH_MSGH_BITS_REMOTE(MACH_MSG_TYPE_COPY_SEND) | MACH_MSGH_BITS_COMPLEX;
    h->msgh_size = (mach_msg_size_t)msgsz;
    h->msgh_remote_port = send_port;
    h->msgh_id = 0x4d4f4a4f; // 'MOJO'
    mach_msg_body_t *body = (mach_msg_body_t *)(mbuf + body_off);
    body->msgh_descriptor_count = 1;
    mach_msg_port_descriptor_t *pd = (mach_msg_port_descriptor_t *)(mbuf + desc_off);
    pd->name = mem_entry;
    pd->disposition = MACH_MSG_TYPE_COPY_SEND;
    pd->type = MACH_MSG_PORT_DESCRIPTOR;
    uint64_t dlen = cm_end;
    memcpy(mbuf + len_off, &dlen, 8);
    memcpy(mbuf + data_off, cm, cm_end);
    kr = mach_msg(h, MACH_SEND_MSG, (mach_msg_size_t)msgsz, 0, MACH_PORT_NULL,
                  MACH_MSG_TIMEOUT_NONE, MACH_PORT_NULL);
    fprintf(stderr, "[HOST] sent ConnectFromBrokerToNonBroker -> kr=%d (ipcz %zuB, msg %zuB)\n",
            kr, cm_end, msgsz);
    free(mbuf);
    return kr == KERN_SUCCESS ? 0 : -1;
}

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
        (char*)"--log-level=0",
        (char*)"--enable-logging=stderr",
        (char*)"--vmodule=*ipcz*=3,*node_connector*=3,*node_link*=3,*channel*=3,*invitation*=3",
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
    snprintf(name, sizeof name, "%s.MachPortRendezvousServer.%d", RZV_BUNDLE, getpid());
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

    // Receive the rendezvous request (header-only + audit trailer).
    struct {
        mach_msg_header_t hdr;
        mach_msg_audit_trailer_t trailer;
    } req;
    memset(&req, 0, sizeof req);
    kr = mach_msg(&req.hdr, MACH_RCV_MSG | MACH_RCV_TIMEOUT |
                  MACH_RCV_TRAILER_TYPE(MACH_MSG_TRAILER_FORMAT_0) |
                  MACH_RCV_TRAILER_ELEMENTS(MACH_RCV_TRAILER_AUDIT),
                  0, sizeof req, server_port, 5000, MACH_PORT_NULL);
    fprintf(stderr, "[HOST] recv request -> kr=%d msgh_id=0x%x reply_port=0x%x\n",
            kr, req.hdr.msgh_id, req.hdr.msgh_remote_port);
    if (kr != KERN_SUCCESS) { kill(pid, SIGKILL); return 1; }

    mach_port_t reply_port = req.hdr.msgh_remote_port;

    // mojo channel_mac: the CHILD must hold the RECEIVE right; the parent keeps a
    // SEND right (send_port_) and sends the handshake. So: allocate R, make a send
    // right for ourselves, then hand the child R's RECEIVE right via MOVE_RECEIVE
    // under rendezvous key N (= --mojo-platform-channel-handle value).
    const uint32_t MOJO_KEY = 3;
    mach_port_t R = MACH_PORT_NULL;
    mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &R);
    mach_port_insert_right(mach_task_self(), R, R, MACH_MSG_TYPE_MAKE_SEND);
    mach_port_t send_port = R; // our send right to the child's receive port
    fprintf(stderr, "[HOST] mojo R=0x%x (child gets RECEIVE, we keep SEND), key=%u\n", R, MOJO_KEY);

    // Build the MRZV reply: base(header+body) + 1 descriptor + 1 uint32 key +
    // uint64 additional_data_length(0), 4-byte aligned. Layout is packed per
    // Chromium CalculateResponseSize, so compose by hand.
    const uint32_t N = 1;
    size_t off_desc = sizeof(mach_msg_base_t);
    size_t off_keys = off_desc + N * sizeof(mach_msg_port_descriptor_t);
    size_t off_len  = off_keys + N * sizeof(uint32_t);
    size_t total    = (off_len + sizeof(uint64_t) + 3) & ~((size_t)3);
    uint8_t *buf = calloc(1, total);
    mach_msg_base_t *base = (mach_msg_base_t *)buf;
    base->header.msgh_bits = MACH_MSGH_BITS(MACH_MSG_TYPE_MOVE_SEND_ONCE, 0) | MACH_MSGH_BITS_COMPLEX;
    base->header.msgh_size = (mach_msg_size_t)total;
    base->header.msgh_remote_port = reply_port;
    base->header.msgh_local_port = MACH_PORT_NULL;
    base->header.msgh_id = 0x4D525A56; // 'MRZV'
    base->body.msgh_descriptor_count = N;
    mach_msg_port_descriptor_t *d = (mach_msg_port_descriptor_t *)(buf + off_desc);
    d[0].name = R;
    d[0].disposition = MACH_MSG_TYPE_MOVE_RECEIVE; // child receives on it; we keep send
    d[0].type = MACH_MSG_PORT_DESCRIPTOR;
    uint32_t *keys = (uint32_t *)(buf + off_keys);
    keys[0] = MOJO_KEY;
    uint64_t data_len = 0;
    memcpy(buf + off_len, &data_len, sizeof data_len); // native endian

    kr = mach_msg(&base->header, MACH_SEND_MSG, (mach_msg_size_t)total, 0,
                  MACH_PORT_NULL, MACH_MSG_TIMEOUT_NONE, MACH_PORT_NULL);
    fprintf(stderr, "[HOST] send MRZV reply -> kr=%d (total=%zu)\n", kr, total);

    // mojo channel_mac handshake: parent (send-right holder) creates its own
    // receive port and sends kChannelMacHandshakeMsgId ('mjhs'=0x6d6a6873) to the
    // child's receive port, carrying our receive port as MAKE_SEND so the child
    // can send back to us.
    mach_port_t parent_recv = MACH_PORT_NULL;
    mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &parent_recv);
    mach_msg_header_t hs; memset(&hs, 0, sizeof hs);
    hs.msgh_bits = MACH_MSGH_BITS(MACH_MSG_TYPE_COPY_SEND, MACH_MSG_TYPE_MAKE_SEND);
    hs.msgh_size = sizeof hs;
    hs.msgh_remote_port = send_port;    // child's receive port (our send right)
    hs.msgh_local_port = parent_recv;   // sent as MAKE_SEND -> child gets send right here
    hs.msgh_id = 0x6d6a6873;            // 'mjhs'
    kr = mach_msg(&hs, MACH_SEND_MSG, sizeof hs, 0, MACH_PORT_NULL, MACH_MSG_TIMEOUT_NONE, MACH_PORT_NULL);
    fprintf(stderr, "[HOST] send handshake 'mjhs' -> kr=%d (to child recv port, reply via 0x%x)\n", kr, parent_recv);

    // NOTE: ACCEPT_INVITEE send disabled until we identify the engine's protocol
    // (legacy node vs ipcz) from its first message. Earlier send was malformed
    // (missing the 4-byte mach_msg_body_t descriptor_count before the u64 length),
    // which the engine reads as descriptor_count!=0 with COMPLEX clear -> malformed
    // -> channel closed. Observe cleanly first.
    if (0) {
        uint8_t cm[16 + 8 + 40]; memset(cm, 0, sizeof cm);
        uint32_t num_bytes = sizeof cm;            // 64
        // Channel::Message::Header
        memcpy(cm + 0, &num_bytes, 4);             // num_bytes
        uint16_t nhb = 16; memcpy(cm + 4, &nhb, 2);// num_header_bytes
        uint16_t mt = 1;  memcpy(cm + 6, &mt, 2);  // message_type = NORMAL
        uint16_t nh = 0;  memcpy(cm + 8, &nh, 2);  // num_handles
        // NodeChannel::Header (type u32 + pad)
        uint32_t ntype = 0; memcpy(cm + 16, &ntype, 4); // ACCEPT_INVITEE = 0
        // AcceptInviteeData: inviter_name(16), token(16), capabilities(8)
        uint64_t inviter_v1 = 0x1122334455667788ULL, inviter_v2 = 0x99aabbccddeeff00ULL;
        uint64_t token_v1   = 0xdeadbeefcafef00dULL, token_v2   = 0x0123456789abcdefULL;
        uint64_t caps = 0;
        memcpy(cm + 24, &inviter_v1, 8); memcpy(cm + 32, &inviter_v2, 8);
        memcpy(cm + 40, &token_v1, 8);   memcpy(cm + 48, &token_v2, 8);
        memcpy(cm + 56, &caps, 8);

        uint8_t out[24 /*not used*/]; (void)out;
        size_t msgsz = sizeof(mach_msg_header_t) + 8 + sizeof cm;
        msgsz = (msgsz + 3) & ~((size_t)3);
        uint8_t *mbuf = calloc(1, msgsz);
        mach_msg_header_t *mh = (mach_msg_header_t *)mbuf;
        mh->msgh_bits = MACH_MSGH_BITS_REMOTE(MACH_MSG_TYPE_COPY_SEND);
        mh->msgh_size = (mach_msg_size_t)msgsz;
        mh->msgh_remote_port = send_port;
        mh->msgh_id = 0x4d4f4a4f; // 'MOJO' inline
        uint64_t len64 = num_bytes;
        memcpy(mbuf + sizeof(mach_msg_header_t), &len64, 8);
        memcpy(mbuf + sizeof(mach_msg_header_t) + 8, cm, sizeof cm);
        kr = mach_msg(mh, MACH_SEND_MSG, (mach_msg_size_t)msgsz, 0, MACH_PORT_NULL,
                      MACH_MSG_TIMEOUT_NONE, MACH_PORT_NULL);
        fprintf(stderr, "[HOST] sent ACCEPT_INVITEE -> kr=%d\n", kr);
    }

    // Receive the child's mojo node-channel messages on parent_recv.
    struct { mach_msg_header_t hdr; uint8_t payload[16384]; } m;
    for (int iter = 0; iter < 4; iter++) {
        memset(&m, 0, sizeof m);
        kr = mach_msg(&m.hdr, MACH_RCV_MSG | MACH_RCV_TIMEOUT, 0, sizeof m,
                      parent_recv, 6000, MACH_PORT_NULL);
        fprintf(stderr, "[HOST] parent_recv[%d] -> kr=%d", iter, kr);
        if (kr != KERN_SUCCESS) { fprintf(stderr, "\n"); break; }
        mach_msg_size_t n = m.hdr.msgh_size > sizeof(mach_msg_header_t)
            ? m.hdr.msgh_size - sizeof(mach_msg_header_t) : 0;
        int complex = (m.hdr.msgh_bits & MACH_MSGH_BITS_COMPLEX) ? 1 : 0;
        fprintf(stderr, " msgh_id=0x%x(%c%c%c%c) size=%u complex=%d body_bytes=%u\n",
                m.hdr.msgh_id,
                (m.hdr.msgh_id>>24)&0xff,(m.hdr.msgh_id>>16)&0xff,(m.hdr.msgh_id>>8)&0xff,m.hdr.msgh_id&0xff,
                m.hdr.msgh_size, complex, n);
        uint8_t *raw = (uint8_t *)(&m.hdr + 1);
        // Inline channel_mac body: [u32 desc_count][u64 len][Channel::Message].
        if (!complex && n >= 12) {
            uint32_t desc_count; memcpy(&desc_count, raw + 0, 4);
            uint64_t dlen;        memcpy(&dlen, raw + 4, 8);
            uint8_t *cm = raw + 12;
            fprintf(stderr, "       [frame] desc_count=%u data_num_bytes=%llu\n",
                    desc_count, (unsigned long long)dlen);
            if (dlen >= 16 && 12 + dlen <= n) {
                // ipcz path: Channel::Message begins with IpczHeader (16B):
                //   uint16 size@0, uint16 num_handles@2, uint32 num_bytes@4,
                //   int64 v2.creation_timeticks_us@8.
                uint16_t ih_size, ih_nh; uint32_t ih_nb;
                memcpy(&ih_size, cm + 0, 2); memcpy(&ih_nh, cm + 2, 2); memcpy(&ih_nb, cm + 4, 4);
                fprintf(stderr, "       [IpczHeader] size=%u num_handles=%u num_bytes=%u\n",
                        ih_size, ih_nh, ih_nb);
                if (ih_size == 16 && ih_nb <= dlen) {
                    // ipcz MessageHeader at cm+16:
                    //   u8 size@0, u8 version@1, u8 message_id@2, reserved0[5],
                    //   SequenceNumber@8, u32 driver_object_data_array@16, u32 reserved1@20.
                    uint8_t *mh = cm + 16;
                    uint8_t mh_size = mh[0], mh_ver = mh[1], mh_id = mh[2];
                    uint32_t mh_doda; memcpy(&mh_doda, mh + 16, 4);
                    const char *name = mh_id==0?"ConnectFromBrokerToNonBroker":
                                       mh_id==1?"ConnectFromNonBrokerToBroker":
                                       mh_id==7?"ConnectFromBrokerToBroker":"?";
                    fprintf(stderr, "       [ipcz MessageHeader] size=%u version=%u message_id=%u(%s) driver_object_data_array=%u\n",
                            mh_size, mh_ver, mh_id, name, mh_doda);
                    // NOTE: engine's params begin at mh+20 (observed), not mh+24 as
                    // upstream M144 sizeof(MessageHeader) implies: the engine's ipcz
                    // snapshot differs by ~4 bytes. Dump from mh+16 so we can realign.
                    fprintf(stderr, "       [ipcz body hex from mh]:");
                    unsigned pn = (unsigned)(ih_nb - 16);
                    for (unsigned i = 0; i < pn && i < 96; i++) fprintf(stderr, " %02x", mh[i]);
                    fprintf(stderr, "\n");
                }
            }
        }
        fprintf(stderr, "       rawbody:");
        for (unsigned i = 0; i < n && i < 128; i++) fprintf(stderr, " %02x", raw[i]);
        fprintf(stderr, "\n");

        // After the engine's first message (ConnectFromNonBrokerToBroker), reply
        // with ConnectFromBrokerToNonBroker + the 128KiB NodeLinkMemory buffer.
        if (iter == 0) {
            fprintf(stderr, "[HOST] replying ConnectFromBrokerToNonBroker...\n");
            send_broker_connect(send_port);
        }
    }

    // Watch the shared NodeLinkMemory for engine writes: if our reply parsed far
    // enough for the engine to map the buffer driver object, ipcz will write into it.
    if (g_nodelink_mem) {
        for (int t = 0; t < 10; t++) {
            unsigned long long acc = 0; int firstnz = -1;
            for (size_t i = 16; i < g_nodelink_sz; i++) {
                if (g_nodelink_mem[i]) { acc += g_nodelink_mem[i]; if (firstnz < 0) firstnz = (int)i; }
            }
            // also watch our header words (engine may bump next_buffer_id / sublink)
            unsigned long long hdr0, hdr8;
            memcpy(&hdr0, g_nodelink_mem + 0, 8); memcpy(&hdr8, g_nodelink_mem + 8, 8);
            fprintf(stderr, "[HOST] buf-watch t=%d: nonzero_beyond16=%llu firstnz=%d hdr[0]=%llu hdr[8]=%llu\n",
                    t, acc, firstnz, hdr0, hdr8);
            if (acc != 0 || hdr0 != 1 || hdr8 != 12) {
                fprintf(stderr, "[HOST] *** ENGINE WROTE TO NODELINKMEMORY - handshake advanced! ***\n");
                break;
            }
            usleep(300000);
        }
    }

    kill(pid, SIGKILL);
    int st; waitpid(pid, &st, 0);
    fprintf(stderr, "[HOST] child reaped status=0x%x\n", st);
    return 0;
}
