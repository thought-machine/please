#include "tools/sandbox/seccomp.h"

#define _GNU_SOURCE
#include <stdio.h>

#ifdef __linux__
#include <asm/unistd.h>
#include <errno.h>
#include <linux/audit.h>
#include <linux/filter.h>
#include <linux/netlink.h>
#include <linux/seccomp.h>
#include <netinet/in.h>
#include <stddef.h>
#include <sys/prctl.h>
#include <sys/socket.h>
#include <sys/syscall.h>

#if defined(__x86_64__)
#define NATIVE_ARCH AUDIT_ARCH_X86_64
#elif defined(__aarch64__)
#define NATIVE_ARCH AUDIT_ARCH_AARCH64
#else
#error "Unsupported architecture"
#endif
// musl's <sys/syscall.h> doesn't pull in <asm/unistd.h>, and very old headers may lack this anyway.
#if defined(__x86_64__) && !defined(__X32_SYSCALL_BIT)
#define __X32_SYSCALL_BIT 0x40000000
#endif
#ifndef __NR_io_uring_setup
#define __NR_io_uring_setup 425
#endif

#define LD(field)       BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, field))
#define JEQ(k, jt, jf)  BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, (k), (jt), (jf))
#define RET(v)          BPF_STMT(BPF_RET | BPF_K, (v))

int apply_seccomp(void) {
  struct sock_filter filter[] = {
    // Kill other ABIs (i386 socketcall, x32) rather than filtering them separately.
    LD(arch),
    JEQ(NATIVE_ARCH, 1, 0),
    RET(SECCOMP_RET_KILL_PROCESS),
    LD(nr),
#ifdef __x86_64__
    BPF_JUMP(BPF_JMP | BPF_JGE | BPF_K, __X32_SYSCALL_BIT, 0, 1),
    RET(SECCOMP_RET_KILL_PROCESS),
#endif
    // io_uring can create sockets without going through socket(2).
    JEQ(__NR_io_uring_setup, 0, 1),
    RET(SECCOMP_RET_ERRNO | ENOSYS),
    // TCP Fast Open connects from sendto/sendmsg/sendmmsg with MSG_FASTOPEN without going through
    // connect(2), which Landlock doesn't check on kernels without the fix for that (stable v6.18.55
    // / v7.2.9). Report it as unsupported, as the kernel does when TFO is disabled by sysctl, so
    // clients can fall back to connect(). Flags are args[2] for sendmsg, args[3] for the others.
    JEQ(__NR_sendmsg, 2, 0),                   // -> sendmsg
    JEQ(__NR_sendto, 3, 0),                    // -> sendto
    JEQ(__NR_sendmmsg, 2, 6),                  // -> sendto, else -> socketpair
    // sendmsg:
    LD(args[2]),
    BPF_JUMP(BPF_JMP | BPF_JA, 1, 0, 0),       // -> flags
    // sendto:
    LD(args[3]),
    // flags:
    BPF_JUMP(BPF_JMP | BPF_JSET | BPF_K, MSG_FASTOPEN, 0, 1),
    RET(SECCOMP_RET_ERRNO | EOPNOTSUPP),
    RET(SECCOMP_RET_ALLOW),
    // socketpair: AF_UNIX only.
    JEQ(__NR_socketpair, 0, 4),
    LD(args[0]),
    JEQ(AF_UNIX, 0, 1),
    RET(SECCOMP_RET_ALLOW),
    RET(SECCOMP_RET_ERRNO | EACCES),
    // Anything other than socket is allowed.
    JEQ(__NR_socket, 1, 0),
    RET(SECCOMP_RET_ALLOW),
    // socket: AF_UNIX; AF_NETLINK + NETLINK_ROUTE; or AF_INET/AF_INET6 + SOCK_STREAM/SOCK_DGRAM +
    // protocol 0/TCP/UDP. Jump offsets are relative to the next instruction; targets are noted.
    LD(args[0]),
    JEQ(AF_UNIX, 14, 0),                       // -> allow
    JEQ(AF_NETLINK, 10, 0),                    // -> netlink
    JEQ(AF_INET, 1, 0),                        // -> inet
    JEQ(AF_INET6, 0, 10),                      // else -> deny
    // inet:
    LD(args[1]),
    BPF_STMT(BPF_ALU | BPF_AND | BPF_K, 0xf),  // strip SOCK_NONBLOCK | SOCK_CLOEXEC
    JEQ(SOCK_STREAM, 1, 0),
    JEQ(SOCK_DGRAM, 0, 6),                     // else -> deny
    LD(args[2]),
    JEQ(0, 5, 0),                              // -> allow
    JEQ(IPPROTO_TCP, 4, 0),                    // -> allow
    JEQ(IPPROTO_UDP, 3, 2),                    // -> allow, else -> deny
    // netlink: NETLINK_ROUTE only (interface / address / route queries). The host network
    // namespace is owned by a user namespace we have no capabilities in, so this is read-only.
    LD(args[2]),
    JEQ(NETLINK_ROUTE, 1, 0),                  // -> allow, else -> deny
    // deny:
    RET(SECCOMP_RET_ERRNO | EACCES),
    // allow:
    RET(SECCOMP_RET_ALLOW),
  };
  struct sock_fprog prog = { .len = sizeof(filter) / sizeof(filter[0]), .filter = filter };
  if (prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER, &prog) != 0) {
    perror("seccomp");
    return 1;
  }
  return 0;
}

#endif
