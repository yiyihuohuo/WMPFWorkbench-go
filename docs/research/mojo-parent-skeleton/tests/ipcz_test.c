// No WeChat bundle or Mach ports required.
#include "../src/ipcz.h"
#include <assert.h>
#include <stdio.h>
#include <string.h>

static uint32_t u32(const uint8_t *p) {
    uint32_t value;
    memcpy(&value, p, sizeof value);
    return value;
}

static void test_request(void) {
    // Observed M144 non-broker connect, with the timestamp normalized.
    uint8_t storage[84] = {0};
    uint8_t *frame = storage + 4; // typical alignment of a descriptor-free frame
    frame[0] = 16;
    frame[4] = 80;
    frame[16] = 24;
    frame[18] = 1;
    frame[40] = 24;
    frame[52] = 8;
    frame[56] = 48;
    frame[64] = 16;
    frame[68] = 1;
    IpczMessage msg;
    assert(ipcz_decode(frame, 80, 0, &msg));
    assert(msg.id == 1 && msg.portals == 8 && msg.params_size == 24);
    assert(!ipcz_decode(frame, 80, 1, &msg));
    for (size_t n = 0; n < 80; ++n) assert(!ipcz_decode(frame, n, 0, &msg));
    const uint8_t corrupt[][2] = {
        {0, 12}, {2, 1}, {4, 79}, {16, 16}, {17, 1}, {19, 1}, {24, 1},
        {32, 48}, {40, 16}, {40, 64}, {44, 1}, {48, 1}, {52, 0}, {52, 13},
        {56, 64}, {64, 8}, {68, 2},
    };
    for (size_t i = 0; i < sizeof corrupt / sizeof corrupt[0]; i++) {
        uint8_t *p = frame + corrupt[i][0];
        uint8_t saved = *p;
        *p = corrupt[i][1];
        assert(!ipcz_decode(frame, 80, 0, &msg));
        *p = saved;
    }
}

static void test_reply(void) {
    uint8_t frame[IPCZ_REPLY_SIZE];
    IpczNames names;
    assert(!ipcz_broker_reply(frame, 0, 0, &names));
    assert(!ipcz_broker_reply(frame, 13, 0, &names));
    assert(ipcz_broker_reply(frame, 8, 123, &names));
    IpczMessage msg;
    assert(ipcz_decode(frame, sizeof frame, 1, &msg));
    assert(msg.id == 0 && msg.params_size == 64);
    assert(!ipcz_decode(frame, sizeof frame, 0, &msg));
    assert(u32(frame) == 0x00010010 && u32(frame + 4) == 184 && u32(frame + 8) == 123);
    const uint8_t *m = frame + 16;
    assert(u32(m + 16) == 104 && u32(m + 24) == 64);
    assert(memcmp(m + 32, m + 48, 16) != 0);
    assert(!memcmp(m + 32, &names.broker, 16) && !memcmp(m + 48, &names.engine, 16));
    assert(u32(m + 64) == 0 && u32(m + 68) == 8 && u32(m + 72) == 0);
    assert(u32(m + 80) == 88 && u32(m + 88) == 16 && u32(m + 92) == 1);
    assert(u32(m + 96) == 0 && u32(m + 100) == 0);
    assert(u32(m + 104) == 16 && u32(m + 108) == 1);
    assert(u32(m + 112) == 120 && u32(m + 116) == 0x00010000);
    assert(u32(m + 120) == 48 && u32(m + 124) == 40);
    assert(u32(m + 128) == 8 && u32(m + 132) == 1);
    assert(u32(m + 136) == 32 && u32(m + 140) == 131072 && u32(m + 144) == 2);
    assert(memcmp(m + 152, (uint8_t[16]){0}, 16) != 0);
}

static void test_referral(void) {
    // M144 ReferNonBroker with a single Mach send right and transport object.
    uint8_t frame[104] = {
        [0] = 16, [2] = 1, [4] = 104, [16] = 24, [18] = 2, [24] = 7, [32] = 48,
        [40] = 24, [48] = 9, [56] = 3, [64] = 16, [68] = 1, [72] = 64,
        [78] = 1, [80] = 24, [84] = 16, [88] = 8, [96] = 1, [102] = 1,
    };
    IpczMessage msg;
    assert(ipcz_decode(frame, sizeof frame, 1, &msg));
    assert(msg.id == 2 && msg.sequence == 7 && msg.referral.id == 9 && msg.referral.portals == 3);
    assert(!ipcz_decode(frame, sizeof frame, 0, &msg));
    const uint8_t invalid[] = {32, 40, 60, 64, 68, 72, 76, 78, 80, 84, 88, 92, 96, 100, 101};
    for (size_t i = 0; i < sizeof invalid; ++i) {
        frame[invalid[i]] ^= 1;
        assert(!ipcz_decode(frame, sizeof frame, 1, &msg));
        frame[invalid[i]] ^= 1;
    }
    uint8_t request[80] = {
        [0] = 16, [4] = 80, [16] = 24, [18] = 3, [40] = 24, [52] = 8,
        [56] = 48, [64] = 16, [68] = 1,
    };
    IpczReferral referral = msg.referral;
    assert(ipcz_decode(request, sizeof request, 0, &msg) && msg.id == 3 && msg.portals == 8);
    IpczNames names = {{1, 2}, {3, 4}};
    uint8_t child[IPCZ_REFERRED_SIZE], engine[IPCZ_ACCEPTED_SIZE];
    assert(!ipcz_referral_replies(child, engine, names, referral, 13, 5, 123));
    assert(ipcz_referral_replies(child, engine, names, referral, msg.portals, 5, 123));
    assert(ipcz_decode(child, sizeof child, 3, &msg));
    assert(msg.id == 4 && msg.params_size == 88 && msg.sequence == 0);
    assert(ipcz_decode(engine, sizeof engine, 2, &msg));
    assert(msg.id == 5 && msg.params_size == 56 && msg.sequence == 5);
    const uint8_t *a = child + 16, *b = engine + 16;
    assert(!memcmp(a + 48, &names.broker, 16) && !memcmp(a + 64, &names.engine, 16));
    assert(!memcmp(a + 32, b + 48, 16)); // assigned child name
    assert(u32(a + 88) == 3 && u32(b + 32) == 9 && u32(b + 44) == 8);
    assert(u32(a + 16) == 144 && u32(a + 148) == 3);
    assert(u32(a + 152) == 176 && u32(a + 160) == 224 && u32(a + 168) == 248);
    assert(u32(b + 16) == 96 && u32(b + 100) == 2);
    assert(u32(b + 104) == 120 && u32(b + 112) == 144);
    assert(!memcmp(a + 224, b + 120, 24)); // matching transport metadata
    assert(!memcmp(a + 248, b + 144, 48)); // same shared buffer and GUID
    assert(memcmp(a + 176, a + 248, 48));  // independent broker link
    uint8_t rejected[IPCZ_REJECTED_SIZE];
    ipcz_reject(rejected, 9, 6, 124);
    assert(ipcz_decode(rejected, sizeof rejected, 0, &msg));
    assert(msg.id == 6 && msg.sequence == 6 && u32(rejected + 48) == 9);
}

static void test_parcel(void) {
    uint8_t frame[216] = {0};
    IpczMessage msg;
    ipcz_query_version(frame, (IpczDestination){11, 1, 0}, 65537, 123);
    assert(ipcz_decode(frame, IPCZ_QUERY_SIZE, 0, &msg));
    assert(msg.id == 20 && msg.sequence == 11 && msg.parcel.sublink == 1);
    assert(msg.parcel.sequence == 0 && msg.parcel.has_mojo_header);
    assert(msg.parcel.method == UINT32_MAX && msg.parcel.request_id == 65537);
    assert(msg.parcel.flags == 1 && !msg.parcel.has_version_result);
    frame[88] = 248; // data array outside message
    assert(!ipcz_decode(frame, IPCZ_QUERY_SIZE, 0, &msg));
    frame[88] = 96;
    frame[116] = 65; // byte count exceeds array
    assert(!ipcz_decode(frame, IPCZ_QUERY_SIZE, 0, &msg));
    frame[116] = 64;
    frame[96] = 96; // router array must have room for whole descriptors
    assert(!ipcz_decode(frame, IPCZ_QUERY_SIZE, 0, &msg));

    // Response with a V3 header and a nonzero version. Reject bad union
    // pointers without treating an unrelated application parcel as fatal.
    memset(frame + 96, 0, sizeof frame - 96);
    frame[4] = 216;
    frame[112] = 104;
    frame[116] = 96;
    frame[120] = 56;
    frame[124] = 3;
    memset(frame + 132, 0xff, 4);
    frame[136] = 2;
    frame[144] = frame[146] = 1;
    frame[152] = 24;
    frame[176] = 24;
    frame[184] = 16;
    frame[192] = 8;
    frame[200] = 16;
    frame[208] = 7;
    assert(ipcz_decode(frame, sizeof frame, 0, &msg));
    assert(msg.parcel.has_version_result && msg.parcel.interface_version == 7);
    assert(msg.parcel.request_id == 65537 && msg.parcel.flags == 2);
    frame[192] = 16;
    assert(ipcz_decode(frame, sizeof frame, 0, &msg) && !msg.parcel.has_version_result);
    frame[192] = 8;
    frame[152] = 255;
    assert(ipcz_decode(frame, sizeof frame, 0, &msg) && !msg.parcel.has_version_result);
}

static void test_browser_bindings(void) {
    uint8_t request[IPCZ_QUERY_SIZE], reply[IPCZ_WECHAT_SIZE];
    IpczDestination primary = {5, 1, 2};
    ipcz_query_version(request, primary, 0x123456789ULL, 0);
    // Keep the parcel envelope, replace Run with a V3 HostInterface request.
    uint32_t method = HOST_EMPTY_REPLY;
    memcpy(request + 132, &method, 4);
    request[120] = 56;
    request[124] = 3;
    request[140] = 0x57;
    memset(request + 152, 0, 32);
    request[152] = 24;
    request[176] = 8;
    IpczMessage msg;
    assert(ipcz_decode(request, sizeof request, 0, &msg) && msg.parcel.empty_request);
    IpczParcel p = msg.parcel;
    size_t bytes = ipcz_host_response(reply, primary, &p, 0, 123);
    assert(bytes == IPCZ_ACK_SIZE && ipcz_decode(reply, bytes, 0, &msg));
    assert(msg.sequence == 5 && msg.parcel.sequence == 2 && msg.parcel.flags == 2);
    assert(msg.parcel.nonce == 0x57 && msg.parcel.request_id == 0x123456789ULL);
    assert(msg.parcel.method == HOST_EMPTY_REPLY && u32(reply + 152) == 8);
    assert(!ipcz_host_response(reply, primary, &p, 17, 0));
    p.method = HOST_BROWSER_REPLY;
    assert(!ipcz_host_response(reply, primary, &p, 1, 0));
    bytes = ipcz_host_response(reply, primary, &p, 17, 0);
    assert(bytes == IPCZ_BROWSER_SIZE && ipcz_decode(reply, bytes, 0, &msg));
    assert(msg.parcel.method == HOST_BROWSER_REPLY && msg.parcel.flags == 2);
    assert(msg.parcel.routers == 1 && msg.parcel.first_sublink == 17);
    assert(u32(reply + 152) == 16 && u32(reply + 160) == 0);
    assert(u32(reply + 92) == 152 && u32(reply + 96) == 168);
    assert(u32(reply + 176) == 0 && u32(reply + 208) == UINT32_MAX);
    p.interface_id = 1;
    assert(!ipcz_host_response(reply, primary, &p, 17, 0));
    p.interface_id = 0;
    p.method = 42;
    assert(!ipcz_host_response(reply, primary, &p, 17, 0));

    const uint8_t bad[][2] = {{136, 0}, {152, 16}, {160, 1}, {176, 16}, {180, 1}};
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        uint8_t *f = request + bad[i][0], saved = *f;
        *f = bad[i][1];
        assert(ipcz_decode(request, sizeof request, 0, &msg) && !msg.parcel.empty_request);
        *f = saved;
    }

    IpczDestination browser = {9, 17, 1};
    assert(!ipcz_bind_wechat(reply, browser, 17, 0));
    assert(!ipcz_bind_wechat(reply, primary, 19, 0));
    assert(ipcz_bind_wechat(reply, browser, 19, 0));
    assert(ipcz_decode(reply, sizeof reply, 0, &msg));
    assert(msg.sequence == 9 && msg.parcel.sublink == 17 && msg.parcel.sequence == 1);
    assert(msg.parcel.method == BROWSER_BIND_RECEIVER && !msg.parcel.flags);
    assert(msg.parcel.inline_bytes == 112 && msg.parcel.first_sublink == 19);
    assert(u32(reply + 152) == 16 && u32(reply + 160) == 8);
    assert(u32(reply + 168) == 24 && u32(reply + 176) == 16);
    assert(u32(reply + 192) == 34 && u32(reply + 196) == 26);
    assert(!memcmp(reply + 200, "applet.mojom.WeChatBrowser", 26));
}

static void test_shared_parcel(void) {
    _Alignas(8) uint8_t memory[IPCZ_MEMORY_SIZE];
    ipcz_init_memory(memory);
    uint64_t id;
    assert(ipcz_allocate_sublink(memory, &id) && id == 12);
    assert(ipcz_allocate_sublink(memory, &id) && id == 13);
    memset(memory + 8, 0xff, 8);
    assert(!ipcz_allocate_sublink(memory, &id));
    memset(memory + 8, 0, 8);
    assert(!ipcz_allocate_sublink(memory, &id));

    uint8_t frame[112] = {
        [0] = 16, [4] = 112, [16] = 24, [18] = 20, [40] = 72, [48] = 17, [68] = 1,
        [85] = 1, // 256-byte fragment
    };
    uint32_t offset = 96000 + 256;
    memcpy(frame + 80, &offset, sizeof offset);
    uint8_t *block = memory + offset;
    block[0] = 96;
    uint8_t *data = block + 8;
    data[0] = 56;
    data[4] = 3;
    memset(data + 12, 0xff, 4);
    data[16] = 2;
    data[24] = 3;
    data[26] = 1;
    data[32] = 24;
    data[56] = 24;
    data[64] = 16;
    data[72] = 8;
    data[80] = 16;
    IpczMessage msg;
    assert(ipcz_decode(frame, sizeof frame, 0, &msg) && !msg.parcel.has_mojo_header);
    assert(ipcz_decode_on_link(frame, sizeof frame, 0, memory, &msg));
    assert(msg.parcel.sublink == 17 && msg.parcel.shared_bytes == 96);
    assert(msg.parcel.has_version_result && msg.parcel.request_id == 65539);
    assert(msg.parcel.interface_version == 0);
    block[0] = 95;
    assert(ipcz_decode_on_link(frame, sizeof frame, 0, memory, &msg));
    assert(!msg.parcel.has_version_result);
    block[0] = 249;
    assert(!ipcz_decode_on_link(frame, sizeof frame, 0, memory, &msg));
    block[0] = 96;
    const uint32_t invalid[] = {0, 8, 1024, 96000, 96257, 98304, 131072, UINT32_MAX};
    for (size_t i = 0; i < sizeof invalid / sizeof invalid[0]; i++) {
        memcpy(frame + 80, &invalid[i], 4);
        assert(!ipcz_decode_on_link(frame, sizeof frame, 0, memory, &msg));
    }
}

static void test_link_memory(void) {
    uint8_t memory[IPCZ_MEMORY_SIZE];
    memset(memory, 0xff, sizeof memory);
    ipcz_init_memory(memory);
    assert(u32(memory) == 1 && u32(memory + 8) == 12);
    memory[0] = memory[8] = 0;
    // Last block of each region, measured from the start of PrimaryBuffer.
    const size_t last[] = {95936, 98048, 101888, 105472, 112640, 126976};
    const int16_t expected[] = {-1484, -9, -8, -4, -4, -4};
    for (size_t i = 0; i < sizeof last / sizeof last[0]; i++) {
        int16_t next;
        memcpy(&next, memory + last[i] + 2, sizeof next);
        assert(next == expected[i]);
        memset(memory + last[i] + 2, 0, sizeof next);
    }
    for (size_t i = 0; i < sizeof memory; i++) assert(memory[i] == 0);
}


static void test_wechat_notify(void) {
    uint8_t frame[256];
    IpczDestination dest = {4, 19, 3};
    assert(!ipcz_wechat_notify(NULL, sizeof frame, dest, 0, NULL, 0));
    assert(!ipcz_wechat_notify(frame, 16, dest, 0, NULL, 0));
    size_t bytes = ipcz_wechat_notify(frame, sizeof frame, dest, -3, NULL, 123);
    assert(bytes == 208);
    IpczMessage msg;
    assert(ipcz_decode(frame, bytes, 0, &msg));
    assert(msg.id == 20 && msg.sequence == 4 && msg.parcel.sublink == 19);
    assert(msg.parcel.sequence == 3 && msg.parcel.has_mojo_header);
    assert(msg.parcel.method == WECHAT_NOTIFY && !msg.parcel.flags);
    assert(msg.parcel.inline_bytes == 88 && !msg.parcel.routers);
    const uint8_t *mojo = frame + 120;
    assert(u32(mojo) == 48 && u32(mojo + 4) == 2 && u32(mojo + 12) == WECHAT_NOTIFY);
    assert(u32(mojo + 32) == 16 && u32(mojo + 40) == 0);
    const uint8_t *params = mojo + 48;
    assert(u32(params) == 40 && u32(params + 4) == 0 && u32(params + 8) == (uint32_t)-3);
    assert(u32(params + 16) == 0 && u32(params + 24) == 0);

    bytes = ipcz_wechat_notify(frame, sizeof frame, dest, 7, "wx", 9);
    assert(bytes == 224 && ipcz_decode(frame, bytes, 0, &msg));
    assert(msg.parcel.method == WECHAT_NOTIFY && msg.parcel.inline_bytes == 104);
    mojo = frame + 120;
    params = mojo + 48;
    assert(u32(params + 8) == 7 && u32(params + 16) == 24);
    assert(u32(params + 40) == 16 && u32(params + 44) == 2);
    assert(!memcmp(params + 48, "wx", 2));
}

int main(void) {
    test_request();
    test_reply();
    test_referral();
    test_parcel();
    test_link_memory();
    test_browser_bindings();
    test_wechat_notify();
    test_shared_parcel();
    puts("ipcz tests passed");
}
