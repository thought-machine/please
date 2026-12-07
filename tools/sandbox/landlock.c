#include "tools/sandbox/landlock.h"

#define _GNU_SOURCE
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

#ifdef __linux__
#include <errno.h>
#include <linux/landlock.h>
#include <string.h>
#include <sys/syscall.h>

// Many distros ship headers that predate the Landlock features we use, so fill in anything missing.
// The uapi is stable and the kernel's ABI version is checked at runtime, so this works regardless
// of which header version we were compiled against.
#ifndef __NR_landlock_create_ruleset
#define __NR_landlock_create_ruleset 444
#endif
#ifndef __NR_landlock_add_rule
#define __NR_landlock_add_rule 445
#endif
#ifndef __NR_landlock_restrict_self
#define __NR_landlock_restrict_self 446
#endif

#ifndef LANDLOCK_ACCESS_NET_CONNECT_TCP
// Headers older than Linux 6.7 have no network rules at all, so we can use the real names.
#define LANDLOCK_ACCESS_NET_CONNECT_TCP (1ULL << 1)
#define LANDLOCK_RULE_NET_PORT 2
struct landlock_net_port_attr {
  __u64 allowed_access;
  __u64 port;
};
#endif

#ifdef LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
typedef struct landlock_ruleset_attr ruleset_attr_t;
#else
// Headers older than Linux 6.12 define struct landlock_ruleset_attr without the scoped field.
#define LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET (1ULL << 0)
#define LANDLOCK_SCOPE_SIGNAL (1ULL << 1)
typedef struct {
  __u64 handled_access_fs;
  __u64 handled_access_net;
  __u64 scoped;
} ruleset_attr_t;
#endif

// Minimum ABI for TCP connect rules (Linux 6.7).
#define LANDLOCK_ABI_NET 4
// Minimum ABI for scoping abstract Unix sockets and signals (Linux 6.12).
#define LANDLOCK_ABI_SCOPE 6

// add_port_rules parses a comma-separated list of ports and allows TCP connect() to each of them.
static int add_port_rules(const int fd, const char* ports) {
  char* copy = strdup(ports);
  if (copy == NULL) {
    perror("strdup");
    return 1;
  }
  int ret = 0;
  char* saveptr;
  for (char* tok = strtok_r(copy, ",", &saveptr); tok; tok = strtok_r(NULL, ",", &saveptr)) {
    char* end;
    const unsigned long port = strtoul(tok, &end, 10);
    if (tok[0] < '0' || tok[0] > '9' || *end != '\0' || port == 0 || port > 65535) {
      fprintf(stderr, "Invalid port in SANDBOX_CONNECT_PORTS: %s\n", tok);
      ret = 1;
      break;
    }
    struct landlock_net_port_attr rule = {
      .allowed_access = LANDLOCK_ACCESS_NET_CONNECT_TCP,
      .port = port,
    };
    if (syscall(__NR_landlock_add_rule, fd, LANDLOCK_RULE_NET_PORT, &rule, 0) != 0) {
      perror("landlock_add_rule");
      ret = 1;
      break;
    }
  }
  free(copy);
  return ret;
}

int apply_landlock(const char* ports) {
  const int abi = syscall(__NR_landlock_create_ruleset, NULL, 0, LANDLOCK_CREATE_RULESET_VERSION);
  if (abi < 0) {
    const int err = errno;
    fprintf(stderr, "SANDBOX_CONNECT_PORTS requires Landlock, which is %s: %s\n",
            err == EOPNOTSUPP ? "disabled on this system" : "not supported by this kernel",
            strerror(err));
    return 1;
  } else if (abi < LANDLOCK_ABI_NET) {
    fprintf(stderr, "SANDBOX_CONNECT_PORTS requires Landlock ABI %d (Linux 6.7), this kernel has ABI %d\n",
            LANDLOCK_ABI_NET, abi);
    return 1;
  }
  ruleset_attr_t attr = {
    .handled_access_net = LANDLOCK_ACCESS_NET_CONNECT_TCP,
    // Older kernels accept the full-size struct as long as unknown fields are zero.
    .scoped = abi >= LANDLOCK_ABI_SCOPE ? LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | LANDLOCK_SCOPE_SIGNAL : 0,
  };
  const int fd = syscall(__NR_landlock_create_ruleset, &attr, sizeof(attr), 0);
  if (fd < 0) {
    perror("landlock_create_ruleset");
    return 1;
  }
  int ret = add_port_rules(fd, ports);
  if (ret == 0 && syscall(__NR_landlock_restrict_self, fd, 0) != 0) {
    perror("landlock_restrict_self");
    ret = 1;
  }
  close(fd);
  return ret;
}

#endif  // __linux__
