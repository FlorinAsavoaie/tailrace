# How tailrace works

This explains what the routers do and why.

## The problem

A route table of the VPC can lead tailnet traffic to only one router. In the
other direction, Tailscale picks one of the routers that advertise a subnet, the
**primary**, and offers no say in which. Without SNAT both must be the same
router.

So for each route table the routers elect a **leader**. Only the leader
advertises the table's subnets, which leaves Tailscale no choice, and the table's
tailnet routes point at it. The hard part is moving both when the leader
changes.

## The parts

Each router runs the same daemon. There is no central one. It talks to

- **tailscaled** on the same machine, to advertise subnets, to learn which are
  approved and which it is primary for, and to ping the other routers;
- **DynamoDB**, through which the routers coordinate;
- **EC2**, to read the VPC's route tables and to change their routes.

The controller knows the last two only as the interfaces `Network` and `Store`
in `internal/controller`. `cmd/tailrace/platform.go` connects them to AWS.

### Hooks

What else a cloud provider has to do for a router is behind a third interface,
`Hooks`. The controller calls each hook in the background and tries again until it
has succeeded, once per start of the daemon:

| Hook | When | On AWS |
|---|---|---|
| `Prepare` | at the start; the router isn't ready before it has succeeded | turns off the source/destination check |
| `Ready` | when the router has read the route tables and its heartbeat says that it is ready | completes the launch hook of the Auto Scaling group |

A leader whose daemon restarts goes on leading meanwhile. `Ready` doesn't mean that
Tailscale has approved any subnets, as a router only finds out by advertising them.

### What is in DynamoDB

All items of a cluster have its name as their partition key, so that a single
strongly consistent query reads everything.

| Item | Written by | Contents |
|---|---|---|
| `router#<instance>` | that router, at every check-in | its heartbeat: zone, Tailscale address, whether it is healthy, ready or leaving, which tables it can serve, which routers it can't reach |
| `table#<route table>` | the leader, or who is about to be | the lease: leader, secondary and term |

Each change of a lease increases its term, and is written on the condition that
the term is still the one that was read. If two routers want the same lease, one
of them fails.

**Leases don't run out.** A leader keeps its lease until another router replaces
it. The `expires` attribute only lets DynamoDB clean up: items are deleted after
24 hours without an update. Leaders renew their leases every 6 hours.

## The loop

A router checks in at a regular interval, and also when tailscaled reports a
change or a router stops or resumes answering pings. Each time it

1. asks tailscaled for its state;
2. writes its heartbeat, and reads all heartbeats and leases;
3. decides which routers are alive;
4. decides for each route table whether to lead it, and updates leases;
5. appoints a secondary for each table it leads;
6. advertises the subnets of the tables it serves, and nothing else except exit
   node routes.

If DynamoDB can't be reached, it stops after step 2. Everything stays as it is,
and nobody takes over from a router that fails meanwhile.

EC2 can be slow, so the route tables are handled in the background: every 2
minutes, to notice new tables, new subnets and routes changed by others, and at once
when the router becomes primary for a table it leads.

## Who leads

When a route table needs a leader, all routers apply the same rules to the same
data. The leader should be, in this order,

1. a router in the zone of the table's subnets;
2. the secondary;
3. any router. The tables are spread over them.

A leader that works is replaced only by a router of the table's own zone, if the
leader is from another one.

The leader appoints the **secondary**: another router of the table's zone if there
is one, otherwise the next one in a ring of all routers. With three routers in
three zones, each leads its own zone and is secondary for one other. A router that
leads several tables spreads them over the others.

With `SAME_ZONE_ONLY`, only routers of the table's zone are considered. Tables
with subnets in several zones have no zone, so nobody serves them.

### Who may take the lead

- Its `Prepare` [hook](#hooks) must have succeeded.
- It must be **ready**, that is, certain of its state in the tailnet. After
  reconnecting, tailscaled says that it is online before it has applied what the
  control plane sent, and until then reports the old routes. So a router is ready
  once it has heard from the control plane, or has been online for 30 seconds.
- To replace a leader that works, it must have been ready for 30 seconds.
  Otherwise a router that keeps failing would cause an interruption each time.
- It must have at least one of the table's subnets **approved** in Tailscale. If
  none is after 10 seconds, it reports itself unfit for the table, and the others
  pass it over.

## Who is alive

A leader is replaced if any of these says that it is gone:

| Source | Notices | After |
|---|---|---|
| its heartbeat is missing | a machine or daemon that is gone | five intervals |
| its heartbeat says that it is unhealthy | `tailscale down`, or lost contact with the control plane | the next check-in |
| Tailscale's control plane says that it is offline | a router that hasn't noticed that itself | up to about a minute |
| most routers can't ping it | the same, but sooner | about 3 seconds, and the next check-ins |

**Heartbeats** contain a value that changes every time. The others measure by
their own clock how long ago it last did, so clocks needn't agree. A router that
hasn't been able to read heartbeats for a while starts measuring afresh, rather
than consider everybody dead.

**Pings** go through Tailscale every second, which heartbeats don't: they go
through AWS. Three misses in a row count as lost, but only for routers that have
answered before, since the tailnet's rules may not allow pings at all.

A failed ping doesn't tell which side is at fault, so the routers vote. One is
lost if more than half of all live routers, itself included, can't reach it. A
router that reaches nobody has no vote, as it is probably cut off itself. With two
routers there is never a majority, so the other three sources have to do.

## Changing the leader

### While the old leader works

This happens when a router takes its own zone back.

1. The new leader advertises the subnets and waits for their approval.
2. It takes the lease.
3. The old leader sees that the new one leads and can serve, and withdraws the
   subnets. This makes Tailscale switch.
4. Once Tailscale says that the new leader is primary, it points the VPC routes
   at itself.

The old leader serves until step 3, so there is no gap by design. Between
Tailscale's switch and that of the VPC routes, the two directions take different
routers for a moment.

### When the old leader is gone

It can't withdraw anything, and Tailscale may take a minute to notice and switch.
The new leader doesn't wait for that. It also advertises each subnet as **two
halves**, such as `10.0.1.0/25` and `10.0.1.128/25` for `10.0.1.0/24`. Being more
specific, they win at once. The VPC routes follow as soon as it is primary for the
halves. It withdraws them when Tailscale has switched the subnets themselves.

This is why `autoApprovers` must cover smaller ranges than the subnets. It is
probably also why connections in other zones pause briefly during a failover: the
client's Tailscale rewrites its routes when the halves come and go.

### When a machine shuts down

The daemon asks systemd whether the whole machine is stopping. If only the daemon
is, it exits and leaves everything as it is, for its next start.

Otherwise its heartbeat says that it is leaving. The others take over as from a
leader that works, without halves, since it withdraws its subnets itself. It waits
until the control plane has confirmed that they are gone, for up to 20 seconds, and
then deletes its heartbeat. If nobody can take over a table, it doesn't wait for
that one.

## Keeping an old leader from interfering

A router can lose Tailscale without noticing, be replaced, and still believe that
it leads. Several things prevent damage:

- Immediately before changing a VPC route, it reads the lease again, and does
  nothing if it isn't the leader any more.
- After changing one, it checks the route tables again 5 seconds later, in case
  another router that was just replaced wrote last.
- A router that finds itself replaced although it seemed fine doesn't trust its
  own state any more. It takes no lead until it has heard from the control plane
  again. This doesn't apply if a router of the table's own zone took it back.

## Route tables

The daemon reads all route tables of the VPC and their subnets. Subnets without an
explicit association belong to the main route table. From these it removes

- subnets in Tailscale's own ranges;
- what `INCLUDE_CIDRS` and `EXCLUDE_CIDRS` don't select, splitting subnets that
  are partly selected;
- tables that have no subnets left;
- tables that already lead a destination to something other than a network
  interface. Whoever set that up wants it, and advertising the subnets without
  getting their answers would break it.

Propagated routes don't count: a static route to the same destination wins over
them.

### Behind a transit gateway

Answers from other networks enter the VPC in the subnets that the transit gateway is
attached to, and follow their route table. So whoever leads that table has to
advertise the ranges of these networks, and the daemon treats them like subnets of
the table. Everything else follows from that: the election, the halves, the approval
and the handover. The routes of the transit gateway and of the other networks never
change.

- **The ranges** are what the route table of the router's own subnet sends to a
  transit gateway, as the router can forward to nothing else. The filters apply to
  them. Default routes are left out, since advertising one makes an exit node.
- **The table** is that of the attachment's subnets. If they use several, these might
  have different leaders, but only one router can be primary for a range. So the
  ranges are left out then, and also if the daemon may not look up the attachment.
  The VPC's own subnets are served regardless.
- **Any other error** in looking that up counts like one in reading the route tables:
  everything stays as it is.

If it finds no route tables at all, it takes that for an error rather than
withdraw everything.

## Pace

The capacity of the DynamoDB table decides how often routers check in. Each reads
the capacity every minute, and compares it to what its own heartbeats and queries
consume: a write unit per KB, and a read unit per 4 KB of the whole cluster. The
interval is what lets all live routers together use 75% of it, but at least 1 and
at most 4 seconds. The rest is for lease changes and the like. Tables billed on
demand have no limit, so the interval is 2 seconds there.

Routers may briefly differ in their interval, so each heartbeat contains it. The
limit of five applies to the longer of the sender's and the reader's.

When a router stops answering pings, the others check in four times as often to
agree on that quickly. They do so for only 10 seconds, and not again for a minute
after that, so that a connection that comes and goes doesn't use up the capacity.
DynamoDB's burst capacity covers this. If the capacity is too small for even the
normal pace, they don't do it at all.
