#include "ipcz.h"
#include <stdlib.h>
#include <string.h>

#if __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error This M144 wire format requires little-endian integers
#endif

typedef struct {
    uint16_t size, handles;
    uint32_t bytes;
    uint64_t ticks_us;
} ChannelHeader;

typedef struct {
    uint8_t size, version, id, reserved[5];
    uint64_t sequence;
    uint32_t objects, padding;
} MessageHeader;

typedef struct { uint32_t size, padding; } StructHeader;
typedef struct { uint32_t bytes, count; } ArrayHeader;
typedef struct {
    uint32_t offset;
    uint16_t first_handle, num_handles;
} DriverObject;

typedef struct {
    ArrayHeader data;
    uint32_t object_size, object_type;
    uint32_t header_size, buffer_size, mode, padding;
    IpczToken guid;
} Buffer;

typedef struct {
    ArrayHeader data;
    uint32_t object_size, object_type, destination;
    uint8_t same_process, peer_trusted, trusted_by_peer, reserved;
} Transport;

typedef struct {
    StructHeader params;
    uint64_t id;
    uint32_t portals, transport_index;
    ArrayHeader objects;
    DriverObject object;
    Transport transport;
} ReferParams;

_Static_assert(sizeof(ReferParams) == 64 && sizeof(Transport) == 24, "referral layout");

typedef struct {
    StructHeader params;
    uint32_t protocol, portals;
    uint32_t features_offset, padding;
    ArrayHeader features;
    uint64_t feature_bits;
} NonBrokerParams;

_Static_assert(sizeof(NonBrokerParams) == 40, "non-broker parameters and feature array");

typedef struct {
    MessageHeader header;
    StructHeader params;
    IpczToken broker, receiver;
    uint32_t protocol, portals, buffer_index, padding;
    uint32_t features_offset, features_padding;
    ArrayHeader features;
    uint64_t feature_bits;
    ArrayHeader objects;
    DriverObject object;
    Buffer buffer;
} BrokerConnect;

typedef struct {
    MessageHeader header;
    StructHeader params;
    IpczToken name, broker, referrer;
    uint32_t broker_version, referrer_version, portals;
    uint32_t broker_buffer, direct_transport, direct_buffer;
    uint32_t broker_features, referrer_features;
    ArrayHeader features_a;
    uint64_t bits_a;
    ArrayHeader features_b;
    uint64_t bits_b;
    ArrayHeader objects;
    DriverObject object[3];
    Buffer broker_memory;
    Transport transport;
    Buffer direct_memory;
} ReferredConnect;

typedef struct {
    MessageHeader header;
    StructHeader params;
    uint64_t referral;
    uint32_t protocol, portals;
    IpczToken name;
    uint32_t transport_index, buffer_index, features_offset, padding;
    ArrayHeader features;
    uint64_t bits;
    ArrayHeader objects;
    DriverObject object[2];
    Transport transport;
    Buffer direct_memory;
} ReferralAccepted;

_Static_assert(sizeof(ReferredConnect) + sizeof(ChannelHeader) == IPCZ_REFERRED_SIZE, "child reply");
_Static_assert(sizeof(ReferralAccepted) + sizeof(ChannelHeader) == IPCZ_ACCEPTED_SIZE, "engine reply");
_Static_assert(sizeof(ChannelHeader) == 16 && sizeof(MessageHeader) == 24, "header layout");
_Static_assert(offsetof(BrokerConnect, features) == 88, "connect layout");
_Static_assert(offsetof(BrokerConnect, objects) == 104, "object table offset");
_Static_assert(offsetof(BrokerConnect, buffer) == 120, "object data offset");
_Static_assert(sizeof(ChannelHeader) + sizeof(BrokerConnect) == IPCZ_REPLY_SIZE, "reply size");

enum { FIRST_REGION = 256 + IPCZ_MAX_PORTALS * 64 };
static const struct { uint16_t size, count; } regions[] = {
    {64, 1484}, {256, 9}, {512, 8}, {1024, 4}, {2048, 4}, {4096, 4},
};

// Block zero of each allocator is its free-list head, never a parcel.
static bool valid_block(uint32_t offset, uint32_t size) {
    uint32_t start = FIRST_REGION;
    for (size_t i = 0; i < sizeof regions / sizeof regions[0]; i++) {
        uint32_t end = start + regions[i].size * regions[i].count;
        if (size == regions[i].size && offset > start && offset < end &&
            (offset - start) % size == 0) return true;
        start = end;
    }
    return false;
}

// M144 AcceptParcel V0, including the parameter header.
typedef struct {
    StructHeader params;
    uint64_t sublink, sequence;
    uint32_t index, parts;
    uint64_t buffer;
    uint32_t offset, size;
    uint32_t data, handles, routers, padding;
    uint32_t first_object, objects;
} ParcelParams;
_Static_assert(sizeof(ParcelParams) == 72, "parcel layout");

static bool read_array(const uint8_t *base, size_t bytes, uint32_t offset,
                       size_t element_size, uint32_t *count) {
    *count = 0;
    if (!offset) return true;
    ArrayHeader array;
    if (offset < sizeof(MessageHeader) + sizeof(ParcelParams) || offset % 8 ||
        offset > bytes || bytes - offset < sizeof array) return false;
    memcpy(&array, base + offset, sizeof array);
    if (array.bytes < sizeof array || array.bytes % 8 || array.bytes > bytes - offset ||
        array.count > (array.bytes - sizeof array) / element_size) return false;
    *count = array.count;
    return true;
}

static bool decode_parcel(const uint8_t *base, size_t bytes, const uint8_t *primary,
                          IpczParcel *out) {
    ParcelParams p;
    memcpy(&p, base + sizeof(MessageHeader), sizeof p);
    out->sublink = p.sublink;
    out->sequence = p.sequence;
    if (p.index >= p.parts ||
        !read_array(base, bytes, p.data, 1, &out->inline_bytes) ||
        !read_array(base, bytes, p.routers, 96, &out->routers)) return false;
    if (out->routers) {
        // RouterDescriptor.new_sublink follows closed_peer_sequence_length.
        memcpy(&out->first_sublink, base + p.routers + sizeof(ArrayHeader) + 8, 8);
    }
    // A parcel need not carry Mojo bindings data. Match known V0..V3 headers
    // before displaying method metadata. Do not log application payloads.
    uint32_t header[6];
    if (p.index) return true;
    const uint8_t *data;
    uint32_t length = out->inline_bytes;
    // The largest prefix used here is a 56-byte V3 header + 40-byte RunResponse.
    uint8_t snapshot[96];
    if (p.buffer == UINT64_MAX) {
        if (length < sizeof header) return true;
        data = base + p.data + sizeof(ArrayHeader);
    } else {
        if (p.data) return false;
        if (p.buffer != 0 || !primary) return true; // Additional buffers not mapped.
        if (!valid_block(p.offset, p.size) || ((uintptr_t)primary & 7)) return false;
        const uint8_t *fragment = primary + p.offset;
        // Pairs with Parcel::CommitData's release store. Bound the copy using
        // the local descriptor, not a second read of the shared length.
        length = __atomic_load_n((const uint32_t *)(const void *)fragment, __ATOMIC_ACQUIRE);
        if (length > p.size - 8) return false;
        out->shared_bytes = length;
        if (length < sizeof header) return true;
        memcpy(snapshot, fragment + 8, length < sizeof snapshot ? length : sizeof snapshot);
        data = snapshot;
    }
    memcpy(header, data, sizeof header);
    const uint32_t sizes[] = {24, 32, 48, 56};
    if (header[1] >= 4 || header[0] != sizes[header[1]] || header[0] > length)
        return true;
    out->has_mojo_header = true;
    out->interface_id = header[2];
    out->method = header[3];
    out->flags = header[4];
    out->nonce = header[5];
    if (header[1]) memcpy(&out->request_id, data + sizeof header, 8);
    // Only recognize the exact handle-free V3 request layout seen on M144.
    if (header[1] == 3 && out->flags == 1 && out->inline_bytes == 64 &&
        !p.handles && !p.routers && !p.objects && p.parts == 1) {
        uint64_t payload, interface_ids, params;
        memcpy(&payload, data + 32, 8);
        memcpy(&interface_ids, data + 40, 8);
        memcpy(&params, data + 56, 8);
        out->empty_request = payload == 24 && interface_ids == 0 && params == 8;
    }
    // RunResponseMessageParams with an inline QueryVersionResult union.
    // Match only the standard contiguous layout, including both relative pointers.
    if (out->method == UINT32_MAX && out->flags == 2 && header[1] &&
        length - header[0] >= 40) {
        uint64_t payload_offset = 0;
        if (header[1] >= 2) {
            memcpy(&payload_offset, data + 32, 8);
            if (payload_offset != header[0] - 32) return true;
        }
        uint32_t result[10];
        memcpy(result, data + header[0], sizeof result);
        if (result[0] == 24 && !result[1] && result[2] == 16 && !result[3] &&
            result[4] == 8 && !result[5] && result[6] == 16 && !result[7]) {
            out->has_version_result = true;
            out->interface_version = result[8];
        }
    }
    return true;
}

// Inline Mach data may be only 4-byte aligned. Copy before reading 64-bit fields.
bool ipcz_decode_on_link(const uint8_t *frame, size_t size, uint32_t handles,
                         const uint8_t *primary, IpczMessage *out) {
    ChannelHeader ch;
    MessageHeader h;
    StructHeader params;
    if (size < sizeof ch + sizeof h + sizeof params) return false;
    memcpy(&ch, frame, sizeof ch);
    if (ch.size != sizeof ch || ch.bytes != size || ch.handles != handles) return false;
    memcpy(&h, frame + sizeof ch, sizeof h);
    if (h.size != sizeof h || h.version || h.padding ||
        memcmp(h.reserved, (uint8_t[5]){0}, sizeof h.reserved)) return false;
    const uint8_t *p = frame + sizeof ch + sizeof h;
    memcpy(&params, p, sizeof params);
    if (params.padding || params.size < sizeof params || params.size % 8 ||
        params.size > size - sizeof ch - sizeof h) return false;
    IpczMessage msg = {.id = h.id, .sequence = h.sequence, .params_size = params.size};
    if (h.id == IPCZ_NONBROKER_CONNECT || h.id == IPCZ_CONNECT_TO_REFERRED_BROKER) {
        // Only the observed V0+V1 layout with one feature word is supported.
        // Advertise no optional features regardless of the peer's feature bits.
        NonBrokerParams request;
        if (size != sizeof ch + sizeof h + sizeof request ||
            handles || h.objects || h.sequence || params.size != 24) return false;
        memcpy(&request, p, sizeof request);
        if (request.protocol || !request.portals || request.portals > IPCZ_MAX_PORTALS ||
            request.features_offset != sizeof h + params.size ||
            request.features.bytes != 16 || request.features.count != 1) return false;
        msg.portals = request.portals;
    } else if (h.id == IPCZ_REFER_NONBROKER) {
        ReferParams r;
        if (size != sizeof ch + sizeof h + sizeof r || handles != 1 ||
            h.objects != 48 || params.size != 24) return false;
        memcpy(&r, p, sizeof r);
        // Only accept a single non-broker endpoint, without a trust upgrade.
        if (!r.portals || r.portals > IPCZ_MAX_PORTALS || r.transport_index ||
            r.objects.bytes != 16 || r.objects.count != 1 || r.object.offset != 64 ||
            r.object.first_handle || r.object.num_handles != 1 ||
            r.transport.data.bytes != 24 || r.transport.data.count != 16 ||
            r.transport.object_size != 8 || r.transport.object_type ||
            r.transport.destination != 1 || r.transport.same_process ||
            r.transport.peer_trusted || r.transport.trusted_by_peer > 1) return false;
        msg.referral = (IpczReferral){r.id, r.portals};
    } else if (h.id == IPCZ_ACCEPT_PARCEL) {
        if (params.size != sizeof(ParcelParams) ||
            !decode_parcel(frame + sizeof ch, size - sizeof ch, primary, &msg.parcel)) return false;
        if (handles || h.objects) msg.parcel.empty_request = false;
    }
    *out = msg;
    return true;
}

static IpczToken random_token(void) {
    IpczToken token;
    do {
        arc4random_buf(&token, sizeof token);
    } while (!token.low && !token.high);
    return token;
}

static Buffer new_buffer(void) {
    return (Buffer){
        .data = {48, 40}, .object_size = 8, .object_type = 1, // kSharedBuffer
        .header_size = 32, .buffer_size = IPCZ_MEMORY_SIZE, .mode = 2, // kUnsafe
        .guid = random_token(),
    };
}

static void encode(uint8_t *frame, const void *payload, size_t size, uint16_t handles,
                   uint64_t ticks_us) {
    ChannelHeader ch = {sizeof ch, handles, (uint32_t)(sizeof ch + size), ticks_us};
    memcpy(frame, &ch, sizeof ch);
    memcpy(frame + sizeof ch, payload, size);
}

bool ipcz_broker_reply(uint8_t frame[IPCZ_REPLY_SIZE], uint32_t portals,
                       uint64_t ticks_us, IpczNames *names) {
    if (!portals || portals > IPCZ_MAX_PORTALS) return false;
    BrokerConnect reply = {
        .header = {.size = sizeof(MessageHeader), .id = IPCZ_BROKER_CONNECT,
                   .objects = offsetof(BrokerConnect, objects)},
        .params = {.size = offsetof(BrokerConnect, features) - sizeof(MessageHeader)},
        .broker = random_token(), .receiver = random_token(),
        .portals = portals,
        .features_offset = offsetof(BrokerConnect, features),
        .features = {16, 1},
        .objects = {16, 1},
        .object = {offsetof(BrokerConnect, buffer), 0, 1},
        .buffer = new_buffer(),
    };
    *names = (IpczNames){reply.broker, reply.receiver};
    encode(frame, &reply, sizeof reply, 1, ticks_us);
    return true;
}

// The new node and the engine get the very same direct-link buffer and GUID,
// but opposite endpoints of a fresh channel. Both negotiate zero feature bits.
bool ipcz_referral_replies(uint8_t child[IPCZ_REFERRED_SIZE], uint8_t engine[IPCZ_ACCEPTED_SIZE],
                           IpczNames names, IpczReferral referral, uint32_t child_portals,
                           uint64_t sequence, uint64_t ticks_us) {
    if (!referral.portals || referral.portals > IPCZ_MAX_PORTALS ||
        !child_portals || child_portals > IPCZ_MAX_PORTALS) return false;
    ReferredConnect connect = {
        .header = {.size = sizeof(MessageHeader), .id = IPCZ_CONNECT_TO_REFERRED_NONBROKER,
                   .objects = offsetof(ReferredConnect, objects)},
        .params = {.size = 88},
        .name = random_token(), .broker = names.broker, .referrer = names.engine,
        .portals = referral.portals, .direct_transport = 1, .direct_buffer = 2,
        .broker_features = offsetof(ReferredConnect, features_a),
        .referrer_features = offsetof(ReferredConnect, features_b),
        .features_a = {16, 1}, .features_b = {16, 1},
        .objects = {32, 3},
        .object = {{offsetof(ReferredConnect, broker_memory), 0, 1},
                   {offsetof(ReferredConnect, transport), 1, 1},
                   {offsetof(ReferredConnect, direct_memory), 2, 1}},
        .broker_memory = new_buffer(),
        .transport = {.data = {24, 16}, .object_size = 8, .destination = 1},
        .direct_memory = new_buffer(),
    };
    ReferralAccepted accepted = {
        .header = {.size = sizeof(MessageHeader), .id = IPCZ_REFERRAL_ACCEPTED,
                   .sequence = sequence, .objects = offsetof(ReferralAccepted, objects)},
        .params = {.size = 56}, .referral = referral.id, .portals = child_portals,
        .name = connect.name, .buffer_index = 1,
        .features_offset = offsetof(ReferralAccepted, features), .features = {16, 1},
        .objects = {24, 2},
        .object = {{offsetof(ReferralAccepted, transport), 0, 1},
                   {offsetof(ReferralAccepted, direct_memory), 1, 1}},
        .transport = connect.transport, .direct_memory = connect.direct_memory,
    };
    encode(child, &connect, sizeof connect, 3, ticks_us);
    encode(engine, &accepted, sizeof accepted, 2, ticks_us);
    return true;
}

void ipcz_reject(uint8_t frame[IPCZ_REJECTED_SIZE], uint64_t id, uint64_t sequence,
                 uint64_t ticks_us) {
    struct { MessageHeader header; StructHeader params; uint64_t id; } reject = {
        .header = {.size = sizeof(MessageHeader), .id = IPCZ_REFERRAL_REJECTED,
                   .sequence = sequence},
        .params = {.size = 16}, .id = id,
    };
    _Static_assert(sizeof reject + sizeof(ChannelHeader) == IPCZ_REJECTED_SIZE, "reject");
    encode(frame, &reject, sizeof reject, 0, ticks_us);
}

typedef struct {
    MessageHeader header;
    ParcelParams parcel;
    ArrayHeader data;
    uint32_t size, version, interface_id, method, flags, nonce;
    uint64_t request;
} InlineMessage;

static InlineMessage inline_message(IpczDestination dest, uint32_t method, uint32_t flags,
                                    uint64_t request, uint32_t nonce, uint32_t payload_bytes) {
    return (InlineMessage){
        .header = {.size = sizeof(MessageHeader), .id = IPCZ_ACCEPT_PARCEL,
                   .sequence = dest.node_sequence},
        .parcel = {.params = {.size = sizeof(ParcelParams)}, .sublink = dest.sublink,
                   .sequence = dest.parcel_sequence, .parts = 1, .buffer = UINT64_MAX,
                   .data = offsetof(InlineMessage, data)},
        .data = {40 + payload_bytes, 32 + payload_bytes},
        .size = 32, .version = 1, .method = method, .flags = flags, .nonce = nonce,
        .request = request,
    };
}

// Standard Mojo interface_control.Run(QueryVersion), with a V1 request header.
void ipcz_query_version(uint8_t frame[IPCZ_QUERY_SIZE], IpczDestination dest,
                        uint64_t request_id, uint64_t ticks_us) {
    struct {
        InlineMessage message;
        uint32_t params_size, params_version, union_size, tag;
        uint64_t query_offset;
        uint32_t query_size, query_version;
    } query = {
        .message = inline_message(dest, UINT32_MAX, 1, request_id, 0, 32),
        .params_size = 24, .union_size = 16, .query_offset = 8, .query_size = 8,
    };
    _Static_assert(sizeof query + sizeof(ChannelHeader) == IPCZ_QUERY_SIZE, "query");
    encode(frame, &query, sizeof query, 0, ticks_us);
}

bool ipcz_allocate_sublink(uint8_t memory[IPCZ_MEMORY_SIZE], uint64_t *id) {
    // M144 without mem_v2: the two processes allocate from one atomic counter.
    uint64_t *counter = (uint64_t *)(void *)(memory + 8);
    uint64_t next = __atomic_load_n(counter, __ATOMIC_RELAXED);
    while (next >= IPCZ_MAX_PORTALS && next < UINT64_MAX) {
        if (__atomic_compare_exchange_n(counter, &next, next + 1, false,
                                        __ATOMIC_RELAXED, __ATOMIC_RELAXED)) {
            *id = next;
            return true;
        }
    }
    return false;
}

// One peripheral router on an otherwise empty message pipe. The portal
// consumes one HandleType::kPortal entry and no Mach rights.
typedef struct {
    ArrayHeader handles;
    uint32_t handle_type, padding;
    ArrayHeader routers;
    uint64_t closed_length, sublink, state_buffer;
    uint8_t remaining_router_fields[72];
} PortalAttachment;

static PortalAttachment attach_portal(InlineMessage *msg, uint32_t offset, uint64_t sublink) {
    msg->parcel.handles = offset;
    msg->parcel.routers = offset + offsetof(PortalAttachment, routers);
    return (PortalAttachment){
        .handles = {16, 1}, .handle_type = 0,
        .routers = {104, 1}, .sublink = sublink, .state_buffer = UINT64_MAX,
    };
}

size_t ipcz_host_response(uint8_t frame[IPCZ_BROWSER_SIZE], IpczDestination dest,
                          const IpczParcel *request, uint64_t new_sublink, uint64_t ticks_us) {
    if (!request->empty_request || !request->has_mojo_header || request->interface_id ||
        request->sublink != 1 || dest.sublink != 1 || request->flags != 1) return 0;

    if (request->method == HOST_EMPTY_REPLY && !new_sublink) {
        struct { InlineMessage message; StructHeader params; } ack = {
            .message = inline_message(dest, request->method, 2, request->request_id, request->nonce, 8),
            .params = {.size = 8},
        };
        _Static_assert(sizeof ack + sizeof(ChannelHeader) == IPCZ_ACK_SIZE, "ack");
        encode(frame, &ack, sizeof ack, 0, ticks_us);
        return IPCZ_ACK_SIZE;
    }
    if (request->method != HOST_BROWSER_REPLY || new_sublink < IPCZ_MAX_PORTALS ||
        new_sublink == UINT64_MAX) return 0;

    // Mojo handle index 0 denotes the sole ipcz portal. Use a peripheral
    // RouterDescriptor, which carries no link state fragment or Mach rights.
    struct BrowserReply {
        InlineMessage message;
        StructHeader params;
        uint32_t handle, version;
        PortalAttachment portal;
    } reply = {
        .message = inline_message(dest, request->method, 2, request->request_id, request->nonce, 16),
        .params = {.size = 16},
    };
    _Static_assert(sizeof reply + sizeof(ChannelHeader) == IPCZ_BROWSER_SIZE, "browser reply");
    reply.portal = attach_portal(&reply.message, offsetof(struct BrowserReply, portal), new_sublink);
    encode(frame, &reply, sizeof reply, 0, ticks_us);
    return IPCZ_BROWSER_SIZE;
}

// flue.mojom.Browser takes a GenericPendingReceiver, containing a relative
// string pointer and a Mojo handle index. Bind only the known browser interface.
bool ipcz_bind_wechat(uint8_t frame[IPCZ_WECHAT_SIZE], IpczDestination dest,
                      uint64_t new_sublink, uint64_t ticks_us) {
    if (dest.sublink < IPCZ_MAX_PORTALS || dest.sublink == UINT64_MAX ||
        new_sublink < IPCZ_MAX_PORTALS || new_sublink == UINT64_MAX ||
        new_sublink == dest.sublink) return false;
    static const char name[] = "applet.mojom.WeChatBrowser";
    struct BindReceiver {
        InlineMessage message;
        StructHeader params;
        uint64_t receiver_offset;
        StructHeader receiver;
        uint64_t name_offset;
        uint32_t handle, padding;
        ArrayHeader string;
        char name[32];
        PortalAttachment portal;
    } bind = {
        .message = inline_message(dest, BROWSER_BIND_RECEIVER, 0, 0, 0, 80),
        .params = {.size = 16}, .receiver_offset = 8,
        .receiver = {.size = 24}, .name_offset = 16,
        .string = {sizeof(ArrayHeader) + sizeof name - 1, sizeof name - 1},
    };
    _Static_assert(sizeof bind + sizeof(ChannelHeader) == IPCZ_WECHAT_SIZE, "receiver");
    _Static_assert(sizeof name <= sizeof bind.name, "interface name");
    memcpy(bind.name, name, sizeof name - 1);
    bind.portal = attach_portal(&bind.message, offsetof(struct BindReceiver, portal), new_sublink);
    encode(frame, &bind, sizeof bind, 0, ticks_us);
    return true;
}

typedef struct {
    uint32_t size, version, interface_id, method, flags, nonce;
    uint64_t request, payload, interfaces;
} MojoHeaderV2;
typedef struct {
    uint32_t size, version;
    int32_t value;
    uint32_t padding;
    uint64_t text, union_head, union_tail;
} NotifyParams;
_Static_assert(sizeof(MojoHeaderV2) == 48 && sizeof(NotifyParams) == 40, "notify layout");

// The WeChatBrowser stub rejects header versions 0 and 1, then follows the
// V2 payload pointer at offset 32. A zero union head means the union is absent.
size_t ipcz_wechat_notify(uint8_t *frame, size_t capacity, IpczDestination dest,
                          int32_t value, const char *text, uint64_t ticks_us) {
    size_t text_len = text ? strlen(text) : 0;
    size_t array_bytes = text ? (sizeof(ArrayHeader) + text_len + 7) & ~(size_t)7 : 0;
    if (!frame || text_len > 1024 || array_bytes > UINT32_MAX) return 0;
    size_t mojo_bytes = sizeof(MojoHeaderV2) + sizeof(NotifyParams) + array_bytes;
    size_t body = sizeof(MessageHeader) + sizeof(ParcelParams) + sizeof(ArrayHeader) + mojo_bytes;
    size_t total = sizeof(ChannelHeader) + body;
    if (total > capacity || total > UINT32_MAX) return 0;

    struct {
        MessageHeader header;
        ParcelParams parcel;
        ArrayHeader data;
    } prefix = {
        .header = {.size = sizeof(MessageHeader), .id = IPCZ_ACCEPT_PARCEL,
                   .sequence = dest.node_sequence},
        .parcel = {.params = {.size = sizeof(ParcelParams)}, .sublink = dest.sublink,
                   .sequence = dest.parcel_sequence, .parts = 1, .buffer = UINT64_MAX,
                   .data = sizeof(MessageHeader) + sizeof(ParcelParams)},
        .data = {(uint32_t)(sizeof(ArrayHeader) + mojo_bytes), (uint32_t)mojo_bytes},
    };
    MojoHeaderV2 mojo = {
        .size = sizeof mojo, .version = 2, .method = WECHAT_NOTIFY,
        .payload = sizeof mojo - 32,
    };
    NotifyParams params = {.size = sizeof params, .value = value};
    if (text) params.text = sizeof params - offsetof(NotifyParams, text);
    memset(frame, 0, total);
    memcpy(frame + sizeof(ChannelHeader), &prefix, sizeof prefix);
    uint8_t *payload = frame + sizeof(ChannelHeader) + sizeof prefix;
    memcpy(payload, &mojo, sizeof mojo);
    memcpy(payload + sizeof mojo, &params, sizeof params);
    if (text) {
        ArrayHeader array = {(uint32_t)array_bytes, (uint32_t)text_len};
        memcpy(payload + sizeof mojo + sizeof params, &array, sizeof array);
        memcpy(payload + sizeof mojo + sizeof params + sizeof array, text, text_len);
    }
    ChannelHeader ch = {sizeof ch, 0, (uint32_t)total, ticks_us};
    memcpy(frame, &ch, sizeof ch);
    return total;
}

void ipcz_init_memory(uint8_t memory[IPCZ_MEMORY_SIZE]) {
    memset(memory, 0, IPCZ_MEMORY_SIZE);
    const uint64_t counters[] = {1, IPCZ_MAX_PORTALS};
    memcpy(memory, counters, sizeof counters);
    // 256-byte header followed by 12 reserved RouterLinkState slots.
    size_t offset = FIRST_REGION;
    for (size_t i = 0; i < sizeof regions / sizeof regions[0]; ++i) {
        offset += regions[i].size * regions[i].count;
        // BlockHeader.next is relative to the following block. End at index 0.
        int16_t next = -regions[i].count;
        memcpy(memory + offset - regions[i].size + 2, &next, sizeof next);
    }
}
