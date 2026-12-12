// Narrow, little-endian Chromium M144 ipcz handshake. All ipcz array offsets
// are measured from MessageHeader, excluding the Mojo channel header.
#ifndef MOJO_PARENT_IPCZ_H
#define MOJO_PARENT_IPCZ_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

enum {
    IPCZ_BROKER_CONNECT = 0,
    IPCZ_NONBROKER_CONNECT = 1,
    IPCZ_REFER_NONBROKER = 2,
    IPCZ_CONNECT_TO_REFERRED_BROKER = 3,
    IPCZ_CONNECT_TO_REFERRED_NONBROKER = 4,
    IPCZ_REFERRAL_ACCEPTED = 5,
    IPCZ_REFERRAL_REJECTED = 6,
    IPCZ_ACCEPT_PARCEL = 20,
    IPCZ_MAX_PORTALS = 12,
    IPCZ_MEMORY_SIZE = 128 * 1024,
    IPCZ_REPLY_SIZE = 184,
    IPCZ_REFERRED_SIZE = 312,
    IPCZ_ACCEPTED_SIZE = 208,
    IPCZ_REJECTED_SIZE = 56,
    IPCZ_QUERY_SIZE = 184,
    IPCZ_ACK_SIZE = 160,
    IPCZ_BROWSER_SIZE = 288,
    IPCZ_WECHAT_SIZE = 352,
    BROWSER_BIND_RECEIVER = 0x07ed871d,
    // Observed applet.mojom.HostInterface ordinals, named for their reply shapes.
    HOST_EMPTY_REPLY = 0x4b3dfb94,
    HOST_BROWSER_REPLY = 0x43f1d568,
    // applet.mojom.WeChatBrowser one-way method. The stub reads an int32, a
    // string, and a union. AddTab and AfterProcessLaunched both send it.
    WECHAT_NOTIFY = 0x44405922,
};

typedef struct { uint64_t low, high; } IpczToken;
typedef struct { IpczToken broker, engine; } IpczNames;
typedef struct { uint64_t id; uint32_t portals; } IpczReferral;

typedef struct {
    uint64_t sublink, sequence;
    uint32_t inline_bytes, shared_bytes, routers;
    uint64_t first_sublink;
    bool has_mojo_header;
    uint32_t interface_id, method, flags, nonce;
    bool empty_request;
    uint64_t request_id;
    bool has_version_result;
    uint32_t interface_version;
} IpczParcel;

typedef struct {
    uint8_t id;
    uint64_t sequence;
    uint32_t portals; // Set only for a validated non-broker connect.
    IpczReferral referral; // Only for a validated ReferNonBroker transport.
    IpczParcel parcel;
    uint32_t params_size;
} IpczMessage;

bool ipcz_decode_on_link(const uint8_t *frame, size_t size, uint32_t handles,
                         const uint8_t *primary, IpczMessage *out);
static inline bool ipcz_decode(const uint8_t *frame, size_t size, uint32_t handles, IpczMessage *out) {
    return ipcz_decode_on_link(frame, size, handles, NULL, out);
}
bool ipcz_broker_reply(uint8_t frame[IPCZ_REPLY_SIZE], uint32_t portals,
                       uint64_t ticks_us, IpczNames *names);
bool ipcz_referral_replies(uint8_t child[IPCZ_REFERRED_SIZE], uint8_t engine[IPCZ_ACCEPTED_SIZE],
                           IpczNames names, IpczReferral referral, uint32_t child_portals,
                           uint64_t sequence, uint64_t ticks_us);
void ipcz_reject(uint8_t frame[IPCZ_REJECTED_SIZE], uint64_t id, uint64_t sequence,
                 uint64_t ticks_us);
// NodeLink messages and per-portal parcels have independent sequences.
typedef struct { uint64_t node_sequence, sublink, parcel_sequence; } IpczDestination;
void ipcz_query_version(uint8_t frame[IPCZ_QUERY_SIZE], IpczDestination dest,
                        uint64_t request_id, uint64_t ticks_us);
size_t ipcz_host_response(uint8_t frame[IPCZ_BROWSER_SIZE], IpczDestination dest,
                          const IpczParcel *request, uint64_t new_sublink, uint64_t ticks_us);
bool ipcz_bind_wechat(uint8_t frame[IPCZ_WECHAT_SIZE], IpczDestination dest,
                      uint64_t new_sublink, uint64_t ticks_us);
// Version-2 one-way call. text may be null. Returns 0 when the buffer is short.
size_t ipcz_wechat_notify(uint8_t *frame, size_t capacity, IpczDestination dest,
                          int32_t value, const char *text, uint64_t ticks_us);
bool ipcz_allocate_sublink(uint8_t memory[IPCZ_MEMORY_SIZE], uint64_t *id);
void ipcz_init_memory(uint8_t memory[IPCZ_MEMORY_SIZE]);

#endif
