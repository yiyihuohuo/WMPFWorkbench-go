#ifndef MOJO_PARENT_BROKER_H
#define MOJO_PARENT_BROKER_H

#include <mach/mach.h>
#include <stdbool.h>

typedef enum { OBSERVE_ONLY, QUERY_VERSION, BIND_BROWSER } BrokerMode;

// Consumes tx (send right) and rx (receive right) after rendezvous. Handles
// channel_mac handshakes, direct connect, and one level of broker referrals.
int broker_run(mach_port_t tx, mach_port_t rx, BrokerMode mode);

#endif
