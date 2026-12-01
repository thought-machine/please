package sandbox_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// These tests cover SANDBOX_CONNECT_PORTS. They re-execute this test binary inside the sandbox as a
// probe (see TestMain), which attempts a series of network operations and reports the result of
// each, so we can assert on exact errnos without depending on tools being installed in the image.

const probeEnv = "SANDBOX_TEST_PROBE"

func TestMain(m *testing.M) {
	if os.Getenv(probeEnv) == "1" {
		os.Exit(runProbe(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// An op is a single operation for the probe to perform. Its name is also the payload it sends,
// so listeners can tell which ops actually got data through.
type op struct {
	name string
	kind string
	args []string
}

func (o op) String() string {
	return strings.Join(append([]string{o.name, o.kind}, o.args...), "|")
}

// runProbe performs each op given on the command line and prints `name=RESULT` for each, where
// RESULT is OK or an errno name (or, for nnp, the NoNewPrivs value).
func runProbe(args []string) int {
	for _, arg := range args {
		parts := strings.Split(arg, "|")
		if len(parts) < 2 {
			continue // Not an op, e.g. a flag added by the test runner.
		}
		o := op{name: parts[0], kind: parts[1], args: parts[2:]}
		result := "OK"
		if err := o.run(); err != nil {
			var errno unix.Errno
			if errors.As(err, &errno) && unix.ErrnoName(errno) != "" {
				result = unix.ErrnoName(errno)
			} else {
				result = "ERR:" + err.Error()
			}
		}
		if o.kind == "nnp" {
			result = noNewPrivs()
		}
		fmt.Printf("%s=%s\n", o.name, result)
	}
	return 0
}

func (o op) run() error {
	atoi := func(i int) int {
		n, err := strconv.Atoi(o.args[i])
		if err != nil {
			panic(err)
		}
		return n
	}
	switch o.kind {
	case "tcp", "tfo", "tfo-sendmsg", "udp":
		sa, family := sockaddr(o.args[0], atoi(1))
		typ := unix.SOCK_STREAM
		if o.kind == "udp" {
			typ = unix.SOCK_DGRAM
		}
		fd, err := unix.Socket(family, typ, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if o.kind == "tfo" {
			// TCP Fast Open connects implicitly from sendto(), not via connect().
			return unix.Sendto(fd, []byte(o.name), unix.MSG_FASTOPEN, sa)
		} else if o.kind == "tfo-sendmsg" {
			_, err := unix.SendmsgN(fd, []byte(o.name), nil, sa, unix.MSG_FASTOPEN)
			return err
		} else if o.kind == "udp" {
			return unix.Sendto(fd, []byte(o.name), 0, sa)
		} else if err := unix.Connect(fd, sa); err != nil {
			return err
		}
		_, err = unix.Write(fd, []byte(o.name))
		return err
	case "bind":
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
			return err
		}
		return unix.Listen(fd, 1)
	case "socket":
		fd, err := unix.Socket(atoi(0), atoi(1), atoi(2))
		if err == nil {
			unix.Close(fd)
		}
		return err
	case "socketpair":
		fds, err := unix.Socketpair(atoi(0), atoi(1), 0)
		if err == nil {
			unix.Close(fds[0])
			unix.Close(fds[1])
		}
		return err
	case "io_uring":
		var params [120]byte // sizeof(struct io_uring_params)
		fd, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params)), 0)
		if errno != 0 {
			return errno
		}
		unix.Close(int(fd))
		return nil
	case "abstract":
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		return unix.Connect(fd, &unix.SockaddrUnix{Name: "@" + o.args[0]})
	case "interfaces":
		_, err := net.Interfaces() // Uses a NETLINK_ROUTE socket
		return err
	case "nnp":
		return nil
	}
	return fmt.Errorf("unknown op kind %s", o.kind)
}

func sockaddr(ip string, port int) (unix.Sockaddr, int) {
	addr := netip.MustParseAddr(ip)
	if addr.Is4() {
		return &unix.SockaddrInet4{Addr: addr.As4(), Port: port}, unix.AF_INET
	}
	return &unix.SockaddrInet6{Addr: addr.As16(), Port: port}, unix.AF_INET6
}

func noNewPrivs() string {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "ERR:" + err.Error()
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "NoNewPrivs:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return "missing"
}

// probeResult is the outcome of one sandbox invocation running the probe.
type probeResult struct {
	results  map[string]string
	stderr   string
	exitCode int
}

// runProbeInSandbox runs the given ops in the sandbox. ports is the value of SANDBOX_CONNECT_PORTS,
// or nil to leave it unset.
func runProbeInSandbox(t *testing.T, ports *string, shareNetwork bool, ops ...op) probeResult {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	args := make([]string, 1, len(ops)+1)
	args[0] = self
	for _, o := range ops {
		args = append(args, o.String())
	}
	cmd := exec.Command(os.Getenv("DATA_PLEASE_SANDBOX"), args...)
	cmd.Env = []string{probeEnv + "=1", "SHARE_MOUNT=1"}
	if shareNetwork {
		cmd.Env = append(cmd.Env, "SHARE_NETWORK=1")
	}
	if ports != nil {
		cmd.Env = append(cmd.Env, "SANDBOX_CONNECT_PORTS="+*ports)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	res := probeResult{results: map[string]string{}}
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr)
		res.exitCode = exitErr.ExitCode()
	}
	res.stderr = stderr.String()
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			res.results[k] = v
		}
	}
	return res
}

// recorder records the payloads received by a listener.
type recorder struct {
	mu  sync.Mutex
	got map[string]bool
}

func (r *recorder) record(payload string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got[payload] = true
}

func (r *recorder) received(payload string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got[payload]
}

// waitFor waits a short while for the given payload to arrive.
func (r *recorder) waitFor(payload string) bool {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if r.received(payload) {
			return true
		}
	}
	return false
}

// listenTCP starts a TCP listener that records everything sent to it. It returns nil if the
// address family isn't available (e.g. no IPv6 on loopback).
func listenTCP(t *testing.T, ip string) (int, *recorder) {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		return 0, nil
	}
	t.Cleanup(func() { l.Close() })
	rec := &recorder{got: map[string]bool{}}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				b, _ := io.ReadAll(conn)
				rec.record(string(b))
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, rec
}

func listenUDP(t *testing.T) (int, *recorder) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	rec := &recorder{got: map[string]bool{}}
	go func() {
		buf := make([]byte, 1024)
		for {
			n, _, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			rec.record(string(buf[:n]))
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr).Port, rec
}

func landlockABI() int {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return -1
	}
	return int(abi)
}

// requireLandlock skips the test if the kernel doesn't support Landlock network rules, after
// checking that the sandbox refuses to run (rather than silently running unrestricted).
func requireLandlock(t *testing.T) int {
	t.Helper()
	abi := landlockABI()
	if abi >= 4 {
		return abi
	}
	ports := "80"
	res := runProbeInSandbox(t, &ports, true, op{name: "nnp", kind: "nnp"})
	require.Equal(t, 1, res.exitCode, "sandbox must refuse to run without Landlock network support")
	require.Contains(t, res.stderr, "SANDBOX_CONNECT_PORTS requires Landlock")
	require.Empty(t, res.results, "probe must not have run")
	t.Skipf("Landlock ABI %d < 4; verified the sandbox refuses to run but can't test restrictions", abi)
	return abi
}

func strPtr(s string) *string { return &s }

func TestConnectPorts(t *testing.T) {
	abi := requireLandlock(t)
	t.Logf("Landlock ABI %d", abi)

	allowed4, allowedRec4 := listenTCP(t, "127.0.0.1")
	denied4, deniedRec4 := listenTCP(t, "127.0.0.1")
	allowed6, allowedRec6 := listenTCP(t, "::1")
	denied6, deniedRec6 := listenTCP(t, "::1")
	udpPort, udpRec := listenUDP(t)
	abstract := fmt.Sprintf("plz-sandbox-test-%d", os.Getpid())
	al, err := net.Listen("unix", "@"+abstract)
	require.NoError(t, err)
	defer al.Close()
	go func() {
		for {
			conn, err := al.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	itoa := strconv.Itoa
	type expectation struct {
		op       op
		result   string    // Expected result, if set
		notOK    bool      // If set, the result must be anything other than OK
		received *recorder // If set, the payload must have arrived here
		notRecv  *recorder // If set, the payload must not have arrived here
		control  string    // Expected result without SANDBOX_CONNECT_PORTS, if set
	}
	exps := []expectation{
		{op: op{"connect-allowed4", "tcp", []string{"127.0.0.1", itoa(allowed4)}}, result: "OK", received: allowedRec4},
		{op: op{"connect-denied4", "tcp", []string{"127.0.0.1", itoa(denied4)}}, result: "EACCES", notRecv: deniedRec4, control: "OK"},
		// TCP Fast Open connects implicitly, which older kernels don't apply Landlock rules to, so
		// seccomp reports it as unsupported regardless of port.
		{op: op{"tfo-allowed4", "tfo", []string{"127.0.0.1", itoa(allowed4)}}, result: unix.ErrnoName(unix.EOPNOTSUPP), notRecv: allowedRec4},
		{op: op{"tfo-denied4", "tfo", []string{"127.0.0.1", itoa(denied4)}}, result: unix.ErrnoName(unix.EOPNOTSUPP), notRecv: deniedRec4},
		{op: op{"tfo-sendmsg-denied4", "tfo-sendmsg", []string{"127.0.0.1", itoa(denied4)}}, result: unix.ErrnoName(unix.EOPNOTSUPP), notRecv: deniedRec4},
		{op: op{"udp", "udp", []string{"127.0.0.1", itoa(udpPort)}}, result: "OK", received: udpRec},
		{op: op{"bind", "bind", nil}, result: "OK"},
		{op: op{"socket-mptcp", "socket", []string{itoa(unix.AF_INET), itoa(unix.SOCK_STREAM), itoa(unix.IPPROTO_MPTCP)}}, result: "EACCES"},
		{op: op{"socket-sctp", "socket", []string{itoa(unix.AF_INET), itoa(unix.SOCK_STREAM), itoa(unix.IPPROTO_SCTP)}}, result: "EACCES"},
		{op: op{"socket-raw", "socket", []string{itoa(unix.AF_INET), itoa(unix.SOCK_RAW), itoa(unix.IPPROTO_ICMP)}}, result: "EACCES"},
		{op: op{"socket-ping", "socket", []string{itoa(unix.AF_INET), itoa(unix.SOCK_DGRAM), itoa(unix.IPPROTO_ICMP)}}, result: "EACCES"},
		{op: op{"socket-packet", "socket", []string{itoa(unix.AF_PACKET), itoa(unix.SOCK_RAW), "0"}}, result: "EACCES"},
		{op: op{"socket-vsock", "socket", []string{itoa(unix.AF_VSOCK), itoa(unix.SOCK_STREAM), "0"}}, result: "EACCES"},
		{op: op{"socket-tcp-nonblock-cloexec", "socket", []string{itoa(unix.AF_INET), itoa(unix.SOCK_STREAM | unix.SOCK_NONBLOCK | unix.SOCK_CLOEXEC), "0"}}, result: "OK"},
		{op: op{"socket-unix", "socket", []string{itoa(unix.AF_UNIX), itoa(unix.SOCK_STREAM), "0"}}, result: "OK"},
		{op: op{"netlink-route", "socket", []string{itoa(unix.AF_NETLINK), itoa(unix.SOCK_RAW | unix.SOCK_CLOEXEC), itoa(unix.NETLINK_ROUTE)}}, result: "OK"},
		{op: op{"netlink-sock-diag", "socket", []string{itoa(unix.AF_NETLINK), itoa(unix.SOCK_RAW), itoa(unix.NETLINK_SOCK_DIAG)}}, result: "EACCES", control: "OK"},
		{op: op{"netlink-netfilter", "socket", []string{itoa(unix.AF_NETLINK), itoa(unix.SOCK_RAW), itoa(unix.NETLINK_NETFILTER)}}, result: "EACCES"},
		{op: op{"interfaces", "interfaces", nil}, result: "OK"},
		{op: op{"socketpair-unix", "socketpair", []string{itoa(unix.AF_UNIX), itoa(unix.SOCK_STREAM)}}, result: "OK"},
		{op: op{"socketpair-inet", "socketpair", []string{itoa(unix.AF_INET), itoa(unix.SOCK_STREAM)}}, result: "EACCES"},
		{op: op{"io_uring", "io_uring", nil}, result: "ENOSYS"},
		{op: op{"nnp", "nnp", nil}, result: "1", control: "0"},
	}
	if allowedRec6 != nil && deniedRec6 != nil {
		exps = append(exps,
			expectation{op: op{"connect-allowed6", "tcp", []string{"::1", itoa(allowed6)}}, result: "OK", received: allowedRec6},
			expectation{op: op{"connect-denied6", "tcp", []string{"::1", itoa(denied6)}}, result: "EACCES", notRecv: deniedRec6, control: "OK"},
		)
	} else {
		t.Log("IPv6 loopback unavailable, skipping IPv6 cases")
	}
	// Abstract Unix sockets are only scoped from Landlock ABI 6; before that they're reachable.
	if abi >= 6 {
		exps = append(exps, expectation{op: op{"abstract", "abstract", []string{abstract}}, notOK: true, control: "OK"})
	} else {
		exps = append(exps, expectation{op: op{"abstract", "abstract", []string{abstract}}, result: "OK"})
	}

	ops := make([]op, len(exps))
	for i, e := range exps {
		ops[i] = e.op
	}

	// First check that, without the restriction, the operations it should block do work. This
	// makes sure that failures below are caused by the restriction and not the environment.
	t.Run("control", func(t *testing.T) {
		res := runProbeInSandbox(t, nil, true, ops...)
		require.Equal(t, 0, res.exitCode, "stderr: %s", res.stderr)
		for _, e := range exps {
			if e.control != "" {
				require.Equal(t, e.control, res.results[e.op.name], "%s without SANDBOX_CONNECT_PORTS", e.op.name)
			}
		}
	})

	// Reset recorders so payloads from the control run don't count.
	for _, rec := range []*recorder{allowedRec4, deniedRec4, allowedRec6, deniedRec6, udpRec} {
		if rec != nil {
			rec.mu.Lock()
			rec.got = map[string]bool{}
			rec.mu.Unlock()
		}
	}

	// Multiple ports, including ones nothing is listening on, to exercise the parsing.
	ports := fmt.Sprintf("1,%d,%d,65535", allowed4, allowed6)
	if allowedRec6 == nil {
		ports = fmt.Sprintf("1,%d,65535", allowed4)
	}
	res := runProbeInSandbox(t, &ports, true, ops...)
	require.Equal(t, 0, res.exitCode, "stderr: %s", res.stderr)
	// Wait for the payloads we expect, so that by the time we check for absent ones, anything
	// that was going to arrive has had time to.
	for _, e := range exps {
		if e.received != nil {
			require.True(t, e.received.waitFor(e.op.name), "%s: payload should have been received", e.op.name)
		}
	}
	for _, e := range exps {
		t.Run(e.op.name, func(t *testing.T) {
			got, present := res.results[e.op.name]
			require.True(t, present, "probe didn't report a result")
			if e.result != "" {
				require.Equal(t, e.result, got)
			}
			if e.notOK {
				require.NotEqual(t, "OK", got)
			}
			if e.notRecv != nil {
				require.False(t, e.notRecv.received(e.op.name), "payload should not have been received")
			}
		})
	}
}

func TestConnectPortsEmptyBlocksAllTCP(t *testing.T) {
	requireLandlock(t)
	port, rec := listenTCP(t, "127.0.0.1")
	res := runProbeInSandbox(t, strPtr(""), true, op{"connect", "tcp", []string{"127.0.0.1", strconv.Itoa(port)}})
	require.Equal(t, 0, res.exitCode, "stderr: %s", res.stderr)
	require.Equal(t, "EACCES", res.results["connect"])
	time.Sleep(100 * time.Millisecond)
	require.False(t, rec.received("connect"))
}

func TestConnectPortsInvalid(t *testing.T) {
	requireLandlock(t)
	for _, ports := range []string{"abc", "80,abc", " 80", "+80", "-80", "0", "65536", "80;443", "80:443"} {
		t.Run(fmt.Sprintf("%q", ports), func(t *testing.T) {
			res := runProbeInSandbox(t, &ports, true, op{name: "nnp", kind: "nnp"})
			require.Equal(t, 1, res.exitCode)
			require.Contains(t, res.stderr, "Invalid port in SANDBOX_CONNECT_PORTS")
			require.Empty(t, res.results, "probe must not have run")
		})
	}
}

func TestConnectPortsSkipsEmptyEntries(t *testing.T) {
	requireLandlock(t)
	port, rec := listenTCP(t, "127.0.0.1")
	ports := fmt.Sprintf(",%d,,", port)
	res := runProbeInSandbox(t, &ports, true, op{"connect", "tcp", []string{"127.0.0.1", strconv.Itoa(port)}})
	require.Equal(t, 0, res.exitCode, "stderr: %s", res.stderr)
	require.Equal(t, "OK", res.results["connect"])
	require.True(t, rec.waitFor("connect"))
}

// The restriction only applies when sharing the host network namespace; with a new one, nothing
// outside is reachable anyway.
func TestConnectPortsIgnoredInNetworkNamespace(t *testing.T) {
	res := runProbeInSandbox(t, strPtr(""), false,
		op{name: "nnp", kind: "nnp"},
		op{"netlink-sock-diag", "socket", []string{strconv.Itoa(unix.AF_NETLINK), strconv.Itoa(unix.SOCK_RAW), strconv.Itoa(unix.NETLINK_SOCK_DIAG)}},
	)
	require.Equal(t, 0, res.exitCode, "stderr: %s", res.stderr)
	require.Equal(t, "0", res.results["nnp"], "no_new_privs should not be set")
	require.Equal(t, "OK", res.results["netlink-sock-diag"], "seccomp filter should not be applied")
}
