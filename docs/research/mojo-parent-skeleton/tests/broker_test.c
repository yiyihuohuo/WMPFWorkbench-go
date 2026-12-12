// Real Mach queues, no engine or bootstrap service. Leave a helper silent to
// verify timeout handling and the actual rejection sent back to the engine.
#include "../src/broker.h"
#include "../src/ipcz.h"
#include <assert.h>
#include <stdio.h>
#include <string.h>

static mach_port_t new_port(void) {
    mach_port_t port;
    assert(mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &port) == KERN_SUCCESS);
    assert(mach_port_insert_right(mach_task_self(), port, port, MACH_MSG_TYPE_MAKE_SEND) == KERN_SUCCESS);
    return port;
}

static void enqueue(mach_port_t rx, const uint8_t *frame, uint64_t bytes, mach_port_t helper) {
    struct { mach_msg_base_t base; uint8_t body[256]; } msg = {0};
    size_t at = 0;
    msg.base.header.msgh_bits = MACH_MSGH_BITS_REMOTE(MACH_MSG_TYPE_COPY_SEND);
    msg.base.header.msgh_remote_port = rx;
    msg.base.header.msgh_id = 0x4d4f4a4f;
    if (helper) {
        mach_msg_port_descriptor_t port = {.name = helper, .type = MACH_MSG_PORT_DESCRIPTOR,
                                           .disposition = MACH_MSG_TYPE_MOVE_SEND};
        msg.base.header.msgh_bits |= MACH_MSGH_BITS_COMPLEX;
        msg.base.body.msgh_descriptor_count = 1;
        memcpy(msg.body, &port, sizeof port);
        at += sizeof port;
    }
    assert(at + 8 + bytes <= sizeof msg.body);
    memcpy(msg.body + at, &bytes, 8);
    memcpy(msg.body + at + 8, frame, bytes);
    mach_msg_size_t size = sizeof msg.base + at + 8 + bytes;
    assert(mach_msg(&msg.base.header, MACH_SEND_MSG | MACH_SEND_TIMEOUT, size, 0, 0, 100, 0)
           == KERN_SUCCESS);
}

static void expect(mach_port_t port, int expected_id) {
    struct { mach_msg_base_t base; uint8_t body[512]; } msg;
    mach_msg_header_t *h = &msg.base.header;
    assert(mach_msg(h, MACH_RCV_MSG | MACH_RCV_TIMEOUT, 0, sizeof msg, port, 100, 0) == KERN_SUCCESS);
    if (expected_id < 0) {
        assert(h->msgh_id == 0x6d6a6873);
    } else {
        assert(h->msgh_id == 0x4d4f4a4f);
        uint32_t count = msg.base.body.msgh_descriptor_count;
        assert(count == (expected_id == IPCZ_BROKER_CONNECT ? 1u : 0u));
        size_t offset = count * sizeof(mach_msg_port_descriptor_t);
        uint64_t bytes;
        memcpy(&bytes, msg.body + offset, 8);
        assert(bytes == h->msgh_size - sizeof msg.base - offset - 8);
        const uint8_t *frame = msg.body + offset + 8;
        IpczMessage decoded;
        assert(ipcz_decode(frame, bytes, count, &decoded) && decoded.id == expected_id);
        if (expected_id == IPCZ_REFERRAL_REJECTED) {
            assert(bytes == IPCZ_REJECTED_SIZE && frame[48] == 9 && decoded.sequence == 0);
        }
    }
    mach_msg_destroy(h);
}

int main(void) {
    const uint8_t connect[80] = {
        [0] = 16, [4] = 80, [16] = 24, [18] = 1, [40] = 24, [52] = 8,
        [56] = 48, [64] = 16, [68] = 1,
    };
    const uint8_t refer[104] = {
        [0] = 16, [2] = 1, [4] = 104, [16] = 24, [18] = 2, [32] = 48,
        [40] = 24, [48] = 9, [56] = 3, [64] = 16, [68] = 1, [72] = 64,
        [78] = 1, [80] = 24, [84] = 16, [88] = 8, [96] = 1, [102] = 1,
    };
    mach_port_t tx = new_port(), rx = new_port(), helper = new_port();
    enqueue(rx, connect, sizeof connect, 0);
    enqueue(rx, refer, sizeof refer, helper);
    mach_port_deallocate(mach_task_self(), rx);
    assert(broker_run(tx, rx, OBSERVE_ONLY) == 4);
    expect(tx, -1);
    expect(tx, IPCZ_BROKER_CONNECT);
    expect(helper, -1);
    expect(tx, IPCZ_REFERRAL_REJECTED);
    mach_port_mod_refs(mach_task_self(), tx, MACH_PORT_RIGHT_RECEIVE, -1);
    mach_port_mod_refs(mach_task_self(), helper, MACH_PORT_RIGHT_RECEIVE, -1);
    puts("Mach referral timeout test passed");
}
