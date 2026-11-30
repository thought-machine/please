#include "tools/sandbox/landlock.h"

#define _GNU_SOURCE
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

#ifdef __linux__
#include <linux/landlock.h>
#include <string.h>
#include <sys/syscall.h>

int apply_landlock(const char* ports) {
  const int abi = syscall(__NR_landlock_create_ruleset, NULL, 0, LANDLOCK_CREATE_RULESET_VERSION);
  if (abi < 6) {
    fprintf(stderr, "Landlock ABI 6 required to restrict network, have %d\n", abi);
    return 1;
  }
  struct landlock_ruleset_attr attr = {
    .handled_access_net = LANDLOCK_ACCESS_NET_CONNECT_TCP,
    .scoped = LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | LANDLOCK_SCOPE_SIGNAL,
  };
  const int fd = syscall(__NR_landlock_create_ruleset, &attr, sizeof(attr), 0);
  if (fd < 0) {
    perror("landlock_create_ruleset");
    return 1;
  }
  char* copy = strdup(ports);
  char* saveptr;
  for (char* tok = strtok_r(copy, ",", &saveptr); tok; tok = strtok_r(NULL, ",", &saveptr)) {
    char* end;
    const unsigned long port = strtoul(tok, &end, 10);
    if (*end != '\0' || port == 0 || port > 65535) {
      fprintf(stderr, "Invalid port in SANDBOX_CONNECT_PORTS: %s\n", tok);
      return 1;
    }
    struct landlock_net_port_attr rule = {
      .allowed_access = LANDLOCK_ACCESS_NET_CONNECT_TCP,
      .port = port,
    };
    if (syscall(__NR_landlock_add_rule, fd, LANDLOCK_RULE_NET_PORT, &rule, 0) != 0) {
      perror("landlock_add_rule");
      return 1;
    }
  }
  free(copy);
  if (syscall(__NR_landlock_restrict_self, fd, 0) != 0) {
    perror("landlock_restrict_self");
    return 1;
  }
  close(fd);
  return 0;
}

#endif  // __linux__
