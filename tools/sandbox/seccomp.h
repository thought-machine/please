// apply_seccomp limits socket creation to Unix, TCP, UDP and NETLINK_ROUTE sockets. Landlock's TCP
// rules only cover IPPROTO_TCP, so other stream protocols (MPTCP, SCTP, SMC) would otherwise bypass
// them. It also blocks io_uring, which can create sockets without going through socket(2), and
// TCP Fast Open (MSG_FASTOPEN), which older kernels let connect without Landlock checking it.
int apply_seccomp(void);
