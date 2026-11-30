// apply_seccomp limits socket creation to Unix, TCP and UDP sockets. Landlock's TCP rules only
// cover IPPROTO_TCP, so other stream protocols (MPTCP, SCTP, SMC) would otherwise bypass them.
int apply_seccomp();
