#include "tools/sandbox/seccomp.h"

#define _GNU_SOURCE
#include <stdio.h>

#ifdef __linux__
#include <errno.h>
#include <linux/audit.h>
#include <linux/filter.h>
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
#endif
#ifndef __NR_io_uring_setup
#define __NR_io_uring_setup 425
#endif

#define LD(field)       BPF_STMT(BPF_LD | BPF_W | BPF_ABS, offsetof(struct seccomp_data, field))
#define JEQ(k, jt, jf)  BPF_JUMP(BPF_JMP | BPF_JEQ | BPF_K, (k), (jt), (jf))
#define RET(v)          BPF_STMT(BPF_RET | BPF_K, (v))

// apply_seccomp limits socket creation to Unix, TCP and UDP sockets. Landlock's TCP rules only
// cover IPPROTO_TCP, so other stream protocols (MPTCP, SCTP, SMC) would otherwise bypass them.
int apply_seccomp() {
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
    // socketpair: AF_UNIX only.
    JEQ(__NR_socketpair, 0, 4),
    LD(args[0]),
    JEQ(AF_UNIX, 0, 1),
    RET(SECCOMP_RET_ALLOW),
    RET(SECCOMP_RET_ERRNO | EACCES),
    // Anything other than socket is allowed.
    JEQ(__NR_socket, 1, 0),
    RET(SECCOMP_RET_ALLOW),
    // socket: AF_UNIX, or AF_INET/AF_INET6 + SOCK_STREAM/SOCK_DGRAM + protocol 0/TCP/UDP.
    LD(args[0]),
    JEQ(AF_UNIX, 11, 0),
    JEQ(AF_INET, 1, 0),
    JEQ(AF_INET6, 0, 8),
    LD(args[1]),
    BPF_STMT(BPF_ALU | BPF_AND | BPF_K, 0xf),  // strip SOCK_NONBLOCK | SOCK_CLOEXEC
    JEQ(SOCK_STREAM, 1, 0),
    JEQ(SOCK_DGRAM, 0, 4),
    LD(args[2]),
    JEQ(0, 3, 0),
    JEQ(IPPROTO_TCP, 2, 0),
    JEQ(IPPROTO_UDP, 1, 0),
    RET(SECCOMP_RET_ERRNO | EACCES),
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
