/* SPDX-License-Identifier: (MIT OR GPL-2.0-only) */
#include "minimal.h"

#define AF_INET 2
#define AF_INET6 10
#define CONNECTING 1
#define CLOSED 2
#define TCP_TIME_WAIT 6
#define TCP_CLOSE 7

enum event_kind { PROCESS_EXEC = 1, PROCESS_EXIT, TCP_CONNECT, TCP_CONNECT_ERROR,
                  TCP_STATE, TCP_CONNECTION_ERROR, PROCESS_FORK };

/* Versioned, little-endian, fixed-size wire ABI; see decoder.go. */
struct event {
    u16 version;
    u16 size;
    u16 kind;
    u16 family;
    u64 monotonic_ns;
    u32 pid;
    u32 parent_pid;
    s32 result;
    u32 state;
    u16 local_port;
    u16 remote_port;
    u8 local_addr[16];
    u8 remote_addr[16];
    char comm[16];
    u32 reserved;
    u64 connection_id;
};
_Static_assert(sizeof(struct event) == 96, "event ABI");

struct filter {
    u32 pid;
    u32 port;
    u32 family;
    u32 state;
    u8 address[16];
};
struct counters {
    u64 ring_dropped;
    u64 tracking_dropped;
    u64 read_dropped;
    u64 emitted;
    u64 filtered;
    u64 high_water;
};
struct owner {
    u64 connection_id;
    u32 pid;
    u32 parent_pid;
    u32 flags;
    u32 entry_family;
    u16 family;
    u16 remote_port;
    u8 remote_addr[16];
    char comm[16];
};

struct { __uint(type, 27); __uint(max_entries, 1048576); } events SEC(".maps");
struct { __uint(type, 2); __uint(max_entries, 1); __type(key, u32); __type(value, struct filter); } config SEC(".maps");
struct { __uint(type, 6); __uint(max_entries, 1); __type(key, u32); __type(value, struct counters); } stats SEC(".maps");
struct { __uint(type, 1); __uint(max_entries, 16384); __type(key, u64); __type(value, struct owner); } owners SEC(".maps");
struct { __uint(type, 2); __uint(max_entries, 1); __type(key, u32); __type(value, u64); } connection_ids SEC(".maps");

INLINE struct counters *get_stats(void)
{
    u32 zero = 0;
    return bpf_map_lookup_elem(&stats, &zero);
}

INLINE struct filter *get_filter(void)
{
    u32 zero = 0;
    return bpf_map_lookup_elem(&config, &zero);
}

INLINE void read_lost(void)
{
    struct counters *s = get_stats();
    if (s)
        __sync_fetch_and_add(&s->read_dropped, 1);
}

INLINE int address_equal(const u8 *a, const u8 *b)
{
    int equal = 1;
#pragma unroll
    for (int i = 0; i < 16; i++)
        equal &= a[i] == b[i];
    return equal;
}

INLINE int matches(struct event *e)
{
    struct filter *f = get_filter();
    if (!f)
        return 0;
    if (f->pid && f->pid != e->pid &&
        (e->kind != PROCESS_FORK || f->pid != e->parent_pid))
        return 0;
    if (f->port && f->port != e->local_port && f->port != e->remote_port)
        return 0;
    if (f->state && (e->kind != TCP_STATE || f->state != e->state))
        return 0;
    if (f->family && (f->family != e->family ||
        (!address_equal(f->address, e->local_addr) && !address_equal(f->address, e->remote_addr))))
        return 0;
    return 1;
}

INLINE void output(struct event *e)
{
    struct counters *s = get_stats();
    if (!s)
        return;
    if (!matches(e)) {
        __sync_fetch_and_add(&s->filtered, 1);
        return;
    }
    u64 pressure = bpf_ringbuf_query(&events, 0);
    if (pressure > s->high_water)
        s->high_water = pressure;
    struct event *slot = bpf_ringbuf_reserve(&events, sizeof(*e), 0);
    if (!slot) {
        __sync_fetch_and_add(&s->ring_dropped, 1);
        return;
    }
    __builtin_memcpy(slot, e, sizeof(*e));
    bpf_ringbuf_submit(slot, 0);
    __sync_fetch_and_add(&s->emitted, 1);
}

INLINE int process_event(struct task_struct *task, u16 kind)
{
    struct event e = { .version = 1, .size = sizeof(e), .kind = kind };
    struct task_struct *parent = 0;
    struct signal_struct *signal = 0;
    int live = 0;
    if (kind == PROCESS_EXIT) {
        if (READ(signal, task, signal) || !signal || READ(live, signal, live.counter)) {
            read_lost();
            return 0;
        }
        /* The last exiting thread ends the process, not necessarily its leader. */
        if (live != 0)
            return 0;
        if (READ(e.result, task, exit_code)) {
            read_lost();
            return 0;
        }
    }
    if (READ(e.pid, task, tgid) || READ(parent, task, real_parent) ||
        !parent || READ(e.parent_pid, parent, tgid) ||
        bpf_get_current_comm(e.comm, sizeof(e.comm))) {
        read_lost();
        return 0;
    }
    e.monotonic_ns = bpf_ktime_get_ns();
    output(&e);
    return 0;
}

SEC("raw_tracepoint/sched_process_exec")
int process_exec(struct raw_args *ctx)
{
    return process_event((struct task_struct *)ctx->args[0], PROCESS_EXEC);
}

SEC("raw_tracepoint/sched_process_exit")
int process_exit(struct raw_args *ctx)
{
    return process_event((struct task_struct *)ctx->args[0], PROCESS_EXIT);
}

SEC("raw_tracepoint/sched_process_fork")
int process_fork(struct raw_args *ctx)
{
    struct task_struct *parent = (struct task_struct *)ctx->args[0];
    struct task_struct *child = (struct task_struct *)ctx->args[1];
    struct event e = { .version = 1, .size = sizeof(e), .kind = PROCESS_FORK };
    u32 child_tid = 0;
    if (READ(child_tid, child, pid) || READ(e.pid, child, tgid)) {
        read_lost();
        return 0;
    }
    /* A new thread in an existing group is not a process creation. */
    if (child_tid != e.pid)
        return 0;
    if (READ(e.parent_pid, parent, tgid) || READ(e.comm, child, comm)) {
        read_lost();
        return 0;
    }
    e.monotonic_ns = bpf_ktime_get_ns();
    output(&e);
    return 0;
}

INLINE int fill_socket(struct event *e, struct sock *sk, struct owner *o)
{
    e->version = 1;
    e->size = sizeof(*e);
    e->monotonic_ns = bpf_ktime_get_ns();
    e->pid = o->pid;
    e->parent_pid = o->parent_pid;
    e->connection_id = o->connection_id;
    e->remote_port = o->remote_port;
    __builtin_memcpy(e->remote_addr, o->remote_addr, sizeof(e->remote_addr));
    __builtin_memcpy(e->comm, o->comm, sizeof(e->comm));
    if (READ(e->family, sk, __sk_common.skc_family) ||
        READ(e->local_port, sk, __sk_common.skc_num))
        return -1;
    if (e->family == AF_INET) {
        if (bpf_probe_read_kernel(e->local_addr, 4,
            __builtin_preserve_access_index(&sk->__sk_common.skc_rcv_saddr)))
            return -1;
        if (o->family != AF_INET) {
            u16 port = 0;
            if (bpf_probe_read_kernel(e->remote_addr, 4,
                __builtin_preserve_access_index(&sk->__sk_common.skc_daddr)) ||
                READ(port, sk, __sk_common.skc_dport))
                return -1;
            __builtin_memset(e->remote_addr + 4, 0, 12);
            e->remote_port = __builtin_bswap16(port);
        }
    } else if (e->family == AF_INET6) {
        if (READ(e->local_addr, sk, __sk_common.skc_v6_rcv_saddr))
            return -1;
    } else {
        return -1;
    }
    return 0;
}

INLINE int connect_enter(struct raw_args *ctx, u32 entry_family)
{
    struct sock *sk = (struct sock *)ctx->args[0];
    const u8 *address = (const u8 *)ctx->args[1];
    int length = (int)ctx->args[2];
    u64 key = (u64)sk;
    struct filter *f = get_filter();
    struct owner *existing = bpf_map_lookup_elem(&owners, &key);
    struct owner o = { .flags = CONNECTING, .entry_family = entry_family };
    o.pid = bpf_get_current_pid_tgid() >> 32;
    if (!f || (f->pid && f->pid != o.pid))
        return 0;
    /* tcp_v6_connect can delegate a mapped address to tcp_v4_connect. */
    if (existing && (existing->flags & CONNECTING))
        return 0;
    if (bpf_probe_read_kernel(&o.family, sizeof(o.family), address) ||
        bpf_probe_read_kernel(&o.remote_port, sizeof(o.remote_port), address + 2)) {
        read_lost();
        return 0;
    }
    o.remote_port = __builtin_bswap16(o.remote_port);
    if (o.family == AF_INET && length >= 16) {
        if (bpf_probe_read_kernel(o.remote_addr, 4, address + 4)) {
            read_lost();
            return 0;
        }
    } else if (o.family == AF_INET6 && length >= 28) {
        if (bpf_probe_read_kernel(o.remote_addr, 16, address + 8)) {
            read_lost();
            return 0;
        }
    } else {
        read_lost();
        return 0;
    }
    struct task_struct *task = bpf_get_current_task();
    struct task_struct *parent = 0;
    if (READ(parent, task, real_parent) || !parent ||
        READ(o.parent_pid, parent, tgid) || bpf_get_current_comm(o.comm, sizeof(o.comm))) {
        read_lost();
        return 0;
    }
    u32 zero = 0;
    u64 *next = bpf_map_lookup_elem(&connection_ids, &zero);
    if (!next) {
        read_lost();
        return 0;
    }
    o.connection_id = __sync_fetch_and_add(next, 1) + 1;
    struct counters *s = get_stats();
    if (existing && s)
        __sync_fetch_and_add(&s->tracking_dropped, 1);
    if (bpf_map_update_elem(&owners, &key, &o, 0)) {
        if (s)
            __sync_fetch_and_add(&s->tracking_dropped, 1);
        return 0;
    }
    struct event e = { .kind = TCP_CONNECT };
    if (fill_socket(&e, sk, &o))
        read_lost();
    else
        output(&e);
    return 0;
}

INLINE int connect_exit(struct raw_args *ctx, u32 entry_family)
{
    struct sock *sk = (struct sock *)ctx->args[0];
    u64 key = (u64)sk;
    struct owner *o = bpf_map_lookup_elem(&owners, &key);
    if (!o || o->entry_family != entry_family)
        return 0;
    s32 result = (s32)ctx->args[3];
    if (result) {
        struct event e = { .kind = TCP_CONNECT_ERROR, .result = result };
        if (fill_socket(&e, sk, o))
            read_lost();
        else
            output(&e);
    }
    u32 old = __sync_fetch_and_and(&o->flags, ~CONNECTING);
    if (result || (old & CLOSED))
        bpf_map_delete_elem(&owners, &key);
    return 0;
}

SEC("fentry/tcp_v4_connect") int connect_v4_enter(struct raw_args *ctx) { return connect_enter(ctx, AF_INET); }
SEC("fexit/tcp_v4_connect") int connect_v4_exit(struct raw_args *ctx) { return connect_exit(ctx, AF_INET); }
SEC("fentry/tcp_v6_connect") int connect_v6_enter(struct raw_args *ctx) { return connect_enter(ctx, AF_INET6); }
SEC("fexit/tcp_v6_connect") int connect_v6_exit(struct raw_args *ctx) { return connect_exit(ctx, AF_INET6); }

SEC("raw_tracepoint/inet_sock_set_state")
int socket_state(struct raw_args *ctx)
{
    struct sock *sk = (struct sock *)ctx->args[0];
    u64 key = (u64)sk;
    struct owner *o = bpf_map_lookup_elem(&owners, &key);
    /* Only outbound connects admitted after activation have known ownership. */
    if (!o)
        return 0;
    struct event e = { .kind = TCP_STATE, .state = (u32)ctx->args[2] };
    if (fill_socket(&e, sk, o)) {
        read_lost();
    } else {
        output(&e);
        if (e.state == TCP_CLOSE) {
            int error = 0;
            if (READ(error, sk, sk_err)) {
                read_lost();
            } else if (error) {
                e.kind = TCP_CONNECTION_ERROR;
                e.result = -error;
                output(&e);
            }
        }
    }
    if ((u32)ctx->args[2] == TCP_CLOSE || (u32)ctx->args[2] == TCP_TIME_WAIT) {
        u32 old = __sync_fetch_and_or(&o->flags, CLOSED);
        if (!(old & CONNECTING))
            bpf_map_delete_elem(&owners, &key);
    }
    return 0;
}

char LICENSE[] SEC("license") = "Dual MIT/GPL";
