# please_sandbox

> [!CAUTION]
> The Please Sandbox isolates builds and tests from each other and from the host, to keep them
> hermetic and to stop them interfering with things by accident. Its restrictions are enforced by
> the kernel, so a process can't simply opt out of them, but it has not been hardened against
> deliberately malicious code and should not yet be relied on as a security boundary. In particular:
>
> - the host filesystem stays readable, apart from paths hidden with `SANDBOX_DIRS`;
> - only the root mount is made read-only; other filesystems mounted below it (e.g.
>   `/run/user/<uid>`, a separate `/home`, or `/tmp` when `TMP_DIR` is under it) stay writable;
> - if `SANDBOX_UID_MAP` maps the user to root inside the sandbox, the sandboxed process keeps its
>   capabilities and can undo the sandbox's mounts, e.g. remount `/` read-write or unmount the
>   directories hidden by `SANDBOX_DIRS`;
> - Unix sockets on the filesystem (e.g. `/var/run/docker.sock`) stay reachable, and could give
>   access to the network or the host;
> - apart from the `SANDBOX_CONNECT_PORTS` filter, there's no seccomp filter, so the sandboxed
>   process can reach the whole kernel API, including creating further user namespaces;
> - with `SANDBOX_CONNECT_PORTS`, only outbound TCP is restricted (see
>   [Restricting TCP connections](#restricting-tcp-connections)).

`please_sandbox` is a wrapper that allows running a given binary in Linux namespaces. By default, it
creates PID, IPC, UTS, user, mount and network namespaces. It also does a bunch of things on the
filesystem:

- if `TMP_DIR` is not set or not under `/tmp`, a tmpfs is mounted over `/tmp` and `TMPDIR` is set to
  `/tmp`. If it is set, `$TMP_DIR` is bind mounted onto `/tmp/plz_sandbox`, which becomes the
  working directory, and the root filesystem is remounted read-only;
- if `SANDBOX_DIRS` is set, we expect a comma-separated list of path that will be hidden with a
  tmpfs;
- if `SANDBOX_FILE_MOUNTS` is set, we expect it to be set to a comma-separated list of key-value
  pairs in the following format: `key:value`. Keys must point to existing paths and will be bind
  mounted to the path given as value;
- if `SANDBOX_UID_MAP` and `SANDBOX_GID_MAP` are set (both are required if either is), we pass
  these arguments to newuidmap/newgidmap to configure uid/gid mappings. The format is 1..n
  space-delimited triples of [id lowerid count], see `man newuidmap`;

Mount and network namespaces can be disabled setting the `SHARE_MOUNT` and `SHARE_NETWORK`
environment variables to `1`. Remounting of `/proc` can be disabled by setting `MOUNT_PROC=0`,
e.g. for systems that don't allow mounting a full `/proc` from a new user namespace (see the
mount namespace notes below).

When the network namespace is used, the loopback interface is brought up with an additional IP
address, which defaults to 10.1.1.1. The `SANDBOX_LOCAL_IP` environment variable can be used
to change this IP, and setting it to the empty string disables the extra address entirely.

## Restricting TCP connections

When the network namespace is shared (`SHARE_NETWORK=1`), setting `SANDBOX_CONNECT_PORTS` to a
comma-separated list of ports (e.g. `443,8080`) restricts outbound TCP connections to those ports.
Setting it to the empty string blocks all outbound TCP connections; leaving it unset applies no
restriction. It's ignored when the sandbox creates its own network namespace, since nothing outside
it is reachable then anyway.

This uses [Landlock](https://docs.kernel.org/userspace-api/landlock.html), which requires Linux 6.7
or later; the sandbox fails rather than running unrestricted on older kernels. It also:

- sets `PR_SET_NO_NEW_PRIVS`, so setuid binaries and file capabilities have no effect;
- installs a seccomp filter that only allows Unix, TCP, UDP and `NETLINK_ROUTE` sockets (so other
  protocols such as MPTCP or SCTP can't bypass the TCP rules), blocks `io_uring` and kills any
  process making syscalls via another ABI (e.g. 32-bit binaries);
- makes TCP Fast Open via `MSG_FASTOPEN` fail with `EOPNOTSUPP` (as if disabled by sysctl), even to
  allowed ports, since older kernels don't apply Landlock's rules to it; clients should fall back
  to `connect()`;
- on Linux 6.12 or later, prevents connecting to abstract Unix sockets and signalling processes
  outside the sandbox.

Note what this does **not** restrict:

- UDP is unrestricted (including DNS and QUIC);
- binding and listening on TCP ports is unrestricted;
- Unix sockets on the filesystem (e.g. `/var/run/docker.sock`) are reachable, and a process
  listening on one may proxy connections elsewhere;
- allowed ports are allowed to any destination address.

## Using the knobs with Please

Please invokes the tool configured in `[sandbox] tool` with the command to run as its arguments,
and sets `SHARE_NETWORK` and `SHARE_MOUNT` itself according to the rule being run. Remote
execution workers invoke the sandbox tool themselves and should set these variables explicitly,
since the binary's defaults apply when they are absent. To set the other knobs, or to override
Please's per-rule choices, point `tool` at a thin wrapper script:

```sh
#!/bin/sh
# please_sandbox, but without remounting /proc.
export MOUNT_PROC=0
exec /path/to/please_sandbox "$@"
```

```ini
[sandbox]
tool = /path/to/noproc_sandbox_wrapper
```

## UID/GID mapping in user namespace

By default, the sandbox only maps the real UID/GID of the user running the sandbox into the namespace.
However, `SANDBOX_UID_MAP` and `SANDBOX_GID_MAP` may be used to define arguments that are passed to
`new*idmap`.

The example below will map the real UID of the user running the sandbox to root and UIDs
from range [100000;165536) to [1;65536) in the child namespace (assuming your UID is 1000):

```bash
$ TMP_DIR=/tmp SANDBOX_UID_MAP="0 $UID 1  1 100000 65536" SANDBOX_GID_MAP="0 $(id -g) 1" please_sandbox cat /proc/self/uid_map
         0       1000          1
         1     100000      65536
```

## Capabilities and other requirements

### Namespaces

Historically, creating Mount, PID, IPC, UTS, and Network namespaces required the heavily overloaded
`CAP_SYS_ADMIN` capability on the host system. However, since Linux 3.8, unprivileged processes can
use User Namespaces to obtain local `CAP_SYS_ADMIN` privileges. This allows processes to create
Mount, PID, IPC, UTS, and Network namespaces without needing host-level root or `CAP_SYS_ADMIN`
privileges.

#### Mount namespace

In addition to the above, when enabling the mount namespace, the sandbox will remount /proc, so any
process that use it will have access to accurate information of the PID namespace (otherwise they'd
still have access to /proc from the parent namespace). There's however a specific edge case in the
Linux kernel, that prevents /proc from being remounted in a mount namespace, when the parent /proc
is not fully visible, [see this commit](https://github.com/torvalds/linux/commit/1b852bceb0d1).

This is an issue with most container runtimes (and therefore Kubernetes), as by default, they will
hide some part of /proc in a container to reduce attack surface, eg
[see this docker PR](https://github.com/docker/cli/pull/1808).

Users of the sandbox have different options:
- unmask /proc (k8s pod `procMount: Unmasked` securityContext option combined with `hostUsers: false`),
- disable the /proc isolation (`MOUNT_PROC=0`), in which case the sandboxed process will be able to see (but not send signals to) processes outside the sandbox,
- disable the mount namespace entirely with `SHARE_MOUNT=1`.
