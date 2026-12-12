// One-shot Chromium M144 broker, limited to the observed macOS inline transport.
#include "broker.h"
#include "ipcz.h"
#include <mach/mach_vm.h>
#include <stdio.h>
#include <string.h>
#include <time.h>

enum { MOJO_INLINE = 0x4d4f4a4f, TIMEOUT_MS = 5000 };

static bool check(kern_return_t kr, const char *op) {
    if (kr == KERN_SUCCESS) return true;
    fprintf(stderr, "[HOST] %s failed: %s (0x%x)\n", op, mach_error_string(kr), kr);
    return false;
}

static bool send_message(mach_msg_header_t *h, const char *label) {
    return check(mach_msg(h, MACH_SEND_MSG | MACH_SEND_TIMEOUT, h->msgh_size,
                          0, MACH_PORT_NULL, TIMEOUT_MS, MACH_PORT_NULL), label);
}

static bool send_handshake(mach_port_t tx, mach_port_t rx) {
    mach_msg_header_t hs = {
        .msgh_bits = MACH_MSGH_BITS(MACH_MSG_TYPE_COPY_SEND, MACH_MSG_TYPE_MAKE_SEND),
        .msgh_size = sizeof hs, .msgh_remote_port = tx, .msgh_local_port = rx,
        .msgh_id = 0x6d6a6873, // mjhs
    };
    return send_message(&hs, "mjhs");
}

enum { MAX_REFERRALS = 8, MAX_FRAMES = 128 };
typedef struct {
    mach_port_t tx, rx;
    mach_vm_address_t mapping, direct_mapping;
    IpczReferral referral;
    uint64_t incoming;
    bool connected;
} Link;

typedef struct {
    Link engine, children[MAX_REFERRALS];
    IpczNames names;
    mach_port_t ports;
    unsigned count, accepted, rejected;
    uint64_t outgoing;
    BrokerMode mode;
    uint64_t main_sequence, browser_sublink, wechat_sublink;
    bool query_sent, query_answered, ack_sent, browser_answered, wechat_answered;
} Broker;

static uint64_t ticks_us(void) {
    return clock_gettime_nsec_np(CLOCK_UPTIME_RAW) / 1000;
}

static bool link_memory(mach_port_t *entry, mach_vm_address_t *mapping) {
    mach_port_t self = mach_task_self();
    memory_object_size_t size = IPCZ_MEMORY_SIZE;
    if (!check(mach_make_memory_entry_64(self, &size, 0, MAP_MEM_NAMED_CREATE | VM_PROT_DEFAULT,
                                         entry, MACH_PORT_NULL), "memory entry")) return false;
    if (size < IPCZ_MEMORY_SIZE ||
        !check(mach_vm_map(self, mapping, IPCZ_MEMORY_SIZE, 0, VM_FLAGS_ANYWHERE, *entry, 0,
                           FALSE, VM_PROT_DEFAULT, VM_PROT_DEFAULT, VM_INHERIT_NONE), "map")) return false;
    ipcz_init_memory((uint8_t *)*mapping);
    return true;
}

static mach_msg_port_descriptor_t copy_send(mach_port_t port) {
    return (mach_msg_port_descriptor_t){.name = port, .type = MACH_MSG_PORT_DESCRIPTOR,
                                        .disposition = MACH_MSG_TYPE_COPY_SEND};
}

// A variable descriptor count changes the alignment of the inline length word.
static bool send_frame(mach_port_t tx, const uint8_t *frame, size_t bytes,
                       const mach_msg_port_descriptor_t *ports, unsigned count) {
    struct {
        mach_msg_base_t base;
        uint8_t body[3 * sizeof(*ports) + 8 + IPCZ_WECHAT_SIZE];
    } msg = {0};
    if (count > 3 || bytes > IPCZ_WECHAT_SIZE || bytes % 4) return false;
    size_t offset = count * sizeof(*ports);
    uint64_t length = bytes;
    if (count) memcpy(msg.body, ports, offset);
    memcpy(msg.body + offset, &length, sizeof length);
    memcpy(msg.body + offset + sizeof length, frame, bytes);
    msg.base.body.msgh_descriptor_count = count;
    msg.base.header = (mach_msg_header_t){
        .msgh_bits = MACH_MSGH_BITS_REMOTE(MACH_MSG_TYPE_COPY_SEND) |
                     (count ? MACH_MSGH_BITS_COMPLEX : 0),
        .msgh_size = (mach_msg_size_t)(sizeof msg.base + offset + 8 + bytes),
        .msgh_remote_port = tx, .msgh_id = MOJO_INLINE,
    };
    return send_message(&msg.base.header, "ipcz frame");
}

static bool send_connect(Broker *b, uint32_t portals) {
    uint8_t frame[IPCZ_REPLY_SIZE];
    mach_port_t entry = MACH_PORT_NULL;
    bool ok = link_memory(&entry, &b->engine.mapping) &&
              ipcz_broker_reply(frame, portals, ticks_us(), &b->names);
    mach_msg_port_descriptor_t port = copy_send(entry);
    if (ok) ok = send_frame(b->engine.tx, frame, sizeof frame, &port, 1);
    if (entry) mach_port_deallocate(mach_task_self(), entry);
    if (ok) fprintf(stderr, "[HOST] sent ConnectFromBrokerToNonBroker portals=%u memory=%u\n",
                    portals, IPCZ_MEMORY_SIZE);
    return ok;
}

static void close_link(Link *link) {
    mach_port_t self = mach_task_self();
    if (link->mapping) mach_vm_deallocate(self, link->mapping, IPCZ_MEMORY_SIZE);
    if (link->direct_mapping) mach_vm_deallocate(self, link->direct_mapping, IPCZ_MEMORY_SIZE);
    if (link->tx) mach_port_deallocate(self, link->tx);
    if (link->rx) mach_port_mod_refs(self, link->rx, MACH_PORT_RIGHT_RECEIVE, -1);
    *link = (Link){0};
}

static bool reject(Broker *b, uint64_t id) {
    uint8_t frame[IPCZ_REJECTED_SIZE];
    ipcz_reject(frame, id, b->outgoing++, ticks_us());
    b->rejected++;
    fprintf(stderr, "[HOST] NonBrokerReferralRejected referral=%llu\n", id);
    return send_frame(b->engine.tx, frame, sizeof frame, NULL, 0);
}

static bool start_referral(Broker *b, IpczReferral referral, uint8_t *descriptor) {
    mach_msg_port_descriptor_t port;
    memcpy(&port, descriptor, sizeof port);
    if (port.disposition != MACH_MSG_TYPE_PORT_SEND || !MACH_PORT_VALID(port.name))
        return reject(b, referral.id);
    for (unsigned i = 0; i < b->count; i++) {
        if (b->children[i].referral.id == referral.id) return false;
    }
    if (b->count == MAX_REFERRALS) return reject(b, referral.id);
    Link *child = &b->children[b->count];
    child->referral = referral;
    child->tx = port.name;
    // Detach before mach_msg_destroy releases the other rights.
    port.name = MACH_PORT_NULL;
    memcpy(descriptor, &port, sizeof port);
    mach_port_t self = mach_task_self();
    if (!check(mach_port_allocate(self, MACH_PORT_RIGHT_RECEIVE, &child->rx), "helper port") ||
        !check(mach_port_move_member(self, child->rx, b->ports), "watch helper") ||
        !send_handshake(child->tx, child->rx)) {
        close_link(child);
        return reject(b, referral.id);
    }
    b->count++;
    return true;
}

static bool accept_referral(Broker *b, Link *child, uint32_t portals) {
    mach_port_t self = mach_task_self(), broker_mem = 0, direct_mem = 0, direct = 0;
    uint8_t to_child[IPCZ_REFERRED_SIZE], to_engine[IPCZ_ACCEPTED_SIZE];
    bool ok = false, moved = false;
    if (!link_memory(&broker_mem, &child->mapping) ||
        !link_memory(&direct_mem, &child->direct_mapping) ||
        !check(mach_port_allocate(self, MACH_PORT_RIGHT_RECEIVE, &direct), "direct port") ||
        !check(mach_port_insert_right(self, direct, direct, MACH_MSG_TYPE_MAKE_SEND), "direct send") ||
        !ipcz_referral_replies(to_child, to_engine, b->names, child->referral, portals,
                               b->outgoing, ticks_us())) goto cleanup;

    // M144 NodeConnectorForBrokerReferral requires the child reply first.
    // The engine then initiates mjhs on the direct transport. The broker
    // retains neither endpoint, and both peers map the same direct_mem.
    mach_msg_port_descriptor_t child_ports[] = {
        copy_send(broker_mem),
        {.name = direct, .type = MACH_MSG_PORT_DESCRIPTOR, .disposition = MACH_MSG_TYPE_MOVE_RECEIVE},
        copy_send(direct_mem),
    };
    mach_msg_port_descriptor_t engine_ports[] = {copy_send(direct), copy_send(direct_mem)};
    moved = send_frame(child->tx, to_child, sizeof to_child, child_ports, 3);
    if (moved) ok = send_frame(b->engine.tx, to_engine, sizeof to_engine, engine_ports, 2);
cleanup:
    if (broker_mem) mach_port_deallocate(self, broker_mem);
    if (direct_mem) mach_port_deallocate(self, direct_mem);
    if (moved) mach_port_deallocate(self, direct);
    else if (direct) {
        mach_port_deallocate(self, direct);
        mach_port_mod_refs(self, direct, MACH_PORT_RIGHT_RECEIVE, -1);
    }
    if (ok) {
        fprintf(stderr, "[HOST] NonBrokerReferralAccepted referral=%llu portals=%u/%u sequence=%llu\n",
                child->referral.id, child->referral.portals, portals, b->outgoing);
        b->outgoing++;
        b->accepted++;
    }
    return ok;
}

// Only inline MOJO messages with port descriptors are supported here.
static const uint8_t *get_frame(const mach_msg_base_t *base, size_t *size) {
    const mach_msg_header_t *h = &base->header;
    if (h->msgh_id != MOJO_INLINE || h->msgh_size < sizeof *base + 8) return NULL;
    uint32_t count = base->body.msgh_descriptor_count;
    size_t available = h->msgh_size - sizeof *base - 8;
    if (!!(h->msgh_bits & MACH_MSGH_BITS_COMPLEX) != !!count ||
        count > available / sizeof(mach_msg_port_descriptor_t)) return NULL;
    const uint8_t *p = (const uint8_t *)base + sizeof *base;
    for (uint32_t i = 0; i < count; i++) {
        mach_msg_port_descriptor_t port;
        memcpy(&port, p, sizeof port);
        if (port.type != MACH_MSG_PORT_DESCRIPTOR) return NULL;
        p += sizeof port;
        available -= sizeof port;
    }
    uint64_t length;
    memcpy(&length, p, sizeof length);
    if (length > available || available - length > 3) return NULL;
    *size = length;
    return p + sizeof length;
}

static void log_message(unsigned index, const Link *link, const Link *engine,
                        const IpczMessage *msg, size_t bytes, uint32_t handles) {
    // Helpers share stderr. Format a whole record before writing it.
    char helper[40] = "", detail[112] = "", routers[64] = "", mojo[80] = "", request[40] = "";
    if (link != engine) snprintf(helper, sizeof helper, "helper=%llu ", link->referral.id);
    if (msg->id == IPCZ_REFER_NONBROKER) {
        snprintf(detail, sizeof detail, " ReferNonBroker referral=%llu portals=%u",
                 msg->referral.id, msg->referral.portals);
    } else if (msg->id == IPCZ_ACCEPT_PARCEL) {
        const IpczParcel *p = &msg->parcel;
        snprintf(detail, sizeof detail, " AcceptParcel sublink=%llu parcel=%llu %s=%u",
                 p->sublink, p->sequence, p->shared_bytes ? "shared" : "inline",
                 p->shared_bytes ? p->shared_bytes : p->inline_bytes);
        if (p->routers)
            snprintf(routers, sizeof routers, " routers=%u first=%llu", p->routers, p->first_sublink);
        if (p->has_mojo_header) {
            snprintf(mojo, sizeof mojo, " interface=%u method=0x%x flags=0x%x",
                     p->interface_id, p->method, p->flags);
            if (p->flags & 3) snprintf(request, sizeof request, " request=%llu", p->request_id);
        }
    }
    fprintf(stderr, "[HOST] recv[%u] %sid=%u sequence=%llu bytes=%zu handles=%u%s%s%s%s\n",
            index, helper, msg->id, msg->sequence, bytes, handles, detail, routers, mojo, request);
}

enum { MAIN_QUERY = 65537, BROWSER_QUERY = 65538, WECHAT_QUERY = 65539 };

static bool send_query(Broker *b, uint64_t sublink, uint64_t request) {
    uint8_t frame[IPCZ_QUERY_SIZE];
    IpczDestination dest = {b->outgoing++, sublink, sublink == 1 ? b->main_sequence++ : 0};
    ipcz_query_version(frame, dest, request, ticks_us());
    if (!send_frame(b->engine.tx, frame, sizeof frame, NULL, 0)) return false;
    fprintf(stderr, "[HOST] sent QueryVersion request=%llu sublink=%llu\n", request, sublink);
    return true;
}

static bool bind_wechat(Broker *b) {
    // QueryVersion used parcel 0 on this pipe. The binder is parcel 1.
    IpczDestination dest = {b->outgoing++, b->browser_sublink, 1};
    uint8_t frame[IPCZ_WECHAT_SIZE];
    if (!ipcz_allocate_sublink((uint8_t *)b->engine.mapping, &b->wechat_sublink) ||
        !ipcz_bind_wechat(frame, dest, b->wechat_sublink, ticks_us()) ||
        !send_frame(b->engine.tx, frame, sizeof frame, NULL, 0)) return false;
    fprintf(stderr, "[HOST] sent bind applet.mojom.WeChatBrowser new_sublink=%llu\n",
            b->wechat_sublink);
    return send_query(b, b->wechat_sublink, WECHAT_QUERY);
}

static bool handle_mojo(Broker *b, const IpczParcel *p) {
    if (b->mode == OBSERVE_ONLY || !p->has_mojo_header || p->interface_id) return true;
    if (p->has_version_result) {
        if (p->sublink == 1 && b->query_sent && p->request_id == MAIN_QUERY)
            b->query_answered = true;
        else if (b->browser_sublink && p->sublink == b->browser_sublink &&
                 p->request_id == BROWSER_QUERY)
            b->browser_answered = true;
        else if (b->wechat_sublink && p->sublink == b->wechat_sublink &&
                 p->request_id == WECHAT_QUERY)
            b->wechat_answered = true;
        else return true;
        fprintf(stderr, "[HOST] QueryVersionResult version=%u request=%llu sublink=%llu\n",
                p->interface_version, p->request_id, p->sublink);
        if (b->browser_answered && !b->wechat_sublink) return bind_wechat(b);
        return true;
    }
    if (p->sublink != 1) return true;
    if (!b->query_sent) {
        if (!send_query(b, 1, MAIN_QUERY)) return false;
        b->query_sent = true;
    }
    if (b->mode != BIND_BROWSER || !p->empty_request) return true;
    bool browser = p->method == HOST_BROWSER_REPLY;
    if (!browser && p->method != HOST_EMPTY_REPLY) return true;
    if (browser ? b->browser_sublink != 0 : b->ack_sent) return true;

    uint64_t sublink = 0;
    if (browser && !ipcz_allocate_sublink((uint8_t *)b->engine.mapping, &sublink)) return false;
    uint8_t frame[IPCZ_BROWSER_SIZE];
    IpczDestination dest = {b->outgoing++, 1, b->main_sequence++};
    size_t bytes = ipcz_host_response(frame, dest, p, sublink, ticks_us());
    if (!bytes || !send_frame(b->engine.tx, frame, bytes, NULL, 0)) return false;
    fprintf(stderr, "[HOST] HostInterface reply method=0x%x request=%llu new_sublink=%llu\n",
            p->method, p->request_id, sublink);
    if (browser) {
        b->browser_sublink = sublink;
        return send_query(b, sublink, BROWSER_QUERY);
    }
    b->ack_sent = true;
    return true;
}

static bool dispatch(Broker *b, Link *link, const IpczMessage *msg,
                     uint8_t *descriptors) {
    bool engine = link == &b->engine;
    if (!link->connected) {
        if (msg->id != (engine ? IPCZ_NONBROKER_CONNECT : IPCZ_CONNECT_TO_REFERRED_BROKER))
            return false;
        link->connected = engine ? send_connect(b, msg->portals)
                                 : accept_referral(b, link, msg->portals);
        if (!engine && !link->connected) {
            uint64_t id = link->referral.id;
            close_link(link);
            link->referral.id = id;
            return reject(b, id);
        }
        return link->connected;
    }
    if (msg->sequence != link->incoming || msg->id <= IPCZ_NONBROKER_CONNECT ||
        (msg->id >= IPCZ_CONNECT_TO_REFERRED_BROKER && msg->id <= IPCZ_REFERRAL_REJECTED))
        return false;
    link->incoming++;
    if (engine && msg->id == IPCZ_ACCEPT_PARCEL) return handle_mojo(b, &msg->parcel);
    if (msg->id == IPCZ_REFER_NONBROKER) {
        if (!engine) return false; // Only one level of referrals in this probe.
        return start_referral(b, msg->referral, descriptors);
    }
    return true;
}

static int observe(Broker *b) {
    mach_port_t self = mach_task_self();
    if (!check(mach_port_allocate(self, MACH_PORT_RIGHT_PORT_SET, &b->ports), "port set") ||
        !check(mach_port_move_member(self, b->engine.rx, b->ports), "watch engine")) return 1;

    const uint64_t deadline = ticks_us() + 8000000;
    for (unsigned i = 0; i < MAX_FRAMES && ticks_us() < deadline; i++) {
        struct { mach_msg_base_t base; uint8_t body[65536]; } msg;
        mach_msg_header_t *h = &msg.base.header;
        kern_return_t kr = mach_msg(h, MACH_RCV_MSG | MACH_RCV_TIMEOUT, 0, sizeof msg,
                                    b->ports, i == 0 ? TIMEOUT_MS : 1500, MACH_PORT_NULL);
        if (kr == MACH_RCV_TIMED_OUT && i > 0) break;
        if (!check(kr, "receive")) return 1;
        Link *link = h->msgh_local_port == b->engine.rx ? &b->engine : NULL;
        for (unsigned j = 0; j < b->count; j++) {
            if (h->msgh_local_port == b->children[j].rx) link = &b->children[j];
        }
        size_t size = 0;
        const uint8_t *frame = get_frame(&msg.base, &size);
        IpczMessage decoded;
        bool valid = link && frame && ipcz_decode_on_link(
            frame, size, msg.base.body.msgh_descriptor_count, (const uint8_t *)link->mapping, &decoded);
        if (valid) {
            log_message(i, link, &b->engine, &decoded, size, msg.base.body.msgh_descriptor_count);
            valid = dispatch(b, link, &decoded, msg.body);
        }
        if (!valid) fprintf(stderr, "[HOST] unexpected frame mach_id=0x%x size=%u\n",
                            h->msgh_id, h->msgh_size);
        mach_msg_destroy(h);
        if (!valid) return 1;
    }
    for (unsigned j = 0; j < b->count; j++) {
        Link *link = &b->children[j];
        if (!link->rx) continue; // Already rejected.
        if (!link->connected) {
            if (!reject(b, link->referral.id)) return 1;
            continue;
        }
        // Snapshot only the shared counter. Its value is diagnostic, never an index.
        uint64_t next = __atomic_load_n((uint64_t *)(link->direct_mapping + 8), __ATOMIC_RELAXED);
        fprintf(stderr, "[HOST] referral=%llu direct next_sublink=%llu\n", link->referral.id, next);
    }
    fprintf(stderr, "[HOST] engine frames=%llu referrals accepted=%u rejected=%u\n",
            b->engine.incoming, b->accepted, b->rejected);
    if (!b->engine.incoming) return 3;
    if (b->rejected) return 4;
    if (b->mode != OBSERVE_ONLY && !b->query_answered) return 5;
    if (b->mode == BIND_BROWSER && (!b->ack_sent || !b->browser_answered)) return 6;
    if (b->mode == BIND_BROWSER && !b->wechat_answered) return 7;
    return 0;
}

int broker_run(mach_port_t tx, mach_port_t rx, BrokerMode mode) {
    Broker broker = {.engine = {.tx = tx, .rx = rx}, .mode = mode};
    int result = send_handshake(tx, rx) ? observe(&broker) : 1;
    for (unsigned i = 0; i < broker.count; ++i) close_link(&broker.children[i]);
    close_link(&broker.engine);
    if (broker.ports)
        mach_port_mod_refs(mach_task_self(), broker.ports, MACH_PORT_RIGHT_PORT_SET, -1);
    return result;
}
