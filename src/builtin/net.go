package builtin

import "github.com/lizongying/nolang/parser"

func init() {
	// net-listen: create TCP listening socket
	// Performs: socket(AF_INET, SOCK_STREAM, 0) + setsockopt(SO_REUSEADDR) + bind + listen
	// Args: host str (IP address), port i64
	// Returns: fd (socket fd, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-listen",
		Params:       []parser.Type{parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Create TCP listening socket. Returns fd (-1 on error)",
		ForwardFunc:  "net-listen",
	})

	// net-dial: create TCP client connection
	// Performs: socket(AF_INET, SOCK_STREAM, 0) + connect
	// Args: host str (IP address), port i64
	// Returns: fd (socket fd, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-dial",
		Params:       []parser.Type{parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Create TCP client connection. Returns fd (-1 on error)",
		ForwardFunc:  "net-dial",
	})

	// net-accept: accept TCP connection
	// Args: listen-fd fd
	// Returns: fd (client socket fd, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-accept",
		Params:       []parser.Type{parser.TypeFd},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Accept TCP connection. Returns client fd (-1 on error)",
		ForwardFunc:  "net-accept",
	})

	// net-accept-nb: non-blocking accept on a listening socket.
	// Puts the listen socket into non-blocking mode (idempotent) and returns
	// immediately when no connection is pending, so the cooperative event loop
	// can poll for connections without blocking the whole scheduler. The accepted
	// socket is also put into non-blocking mode.
	// Args: listen-fd fd
	// Returns: fd (client socket fd; >=0 accepted, -2 would-block, -1 error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-accept-nb",
		Params:       []parser.Type{parser.TypeFd},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Non-blocking accept (listen fd set non-blocking). Returns client fd (>=0), -2=would-block, -1=error",
		ForwardFunc:  "net-accept-nb",
	})

	// net-recv-nb: non-blocking receive on a connected socket (MSG_DONTWAIT).
	// Unlike net-recv (which blocks until data arrives), this returns
	// immediately when no data is available.
	// Args: fd, buf str|[]byte, n i64
	// Returns: read-n i64
	//   > 0 : bytes received
	//     0 : connection closed (peer sent FIN)
	//    -1 : hard error
	//    -2 : would block (no data available right now)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-recv-nb",
		Params:       []parser.Type{parser.TypeFd, parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Non-blocking receive (MSG_DONTWAIT). Returns bytes (>0), 0=closed, -1=error, -2=would-block",
		ForwardFunc:  "net-recv-nb",
	})

	// net-send: send data on connected socket
	// Args: fd, data str|[]byte, n i64
	// Returns: written i64 (bytes sent, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-send",
		Params:       []parser.Type{parser.TypeFd, parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Send data on connected socket. Accepts str or []byte. Returns bytes sent (-1 on error)",
		ForwardFunc:  "net-send",
	})

	// net-recv: receive data on connected socket
	// Args: fd, buf str|[]byte, n i64
	// Returns: read-n i64 (bytes received, -1 on error, 0 on connection closed)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-recv",
		Params:       []parser.Type{parser.TypeFd, parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Receive data on connected socket. Accepts str or []byte buffer. Returns bytes received (-1 on error, 0 on closed)",
		ForwardFunc:  "net-recv",
	})

	// net-udp-open: create a UDP socket
	// Performs: socket(AF_INET, SOCK_DGRAM, 0)
	// Args: none
	// Returns: fd (socket fd, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-udp-open",
		Params:       []parser.Type{},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Create UDP socket (SOCK_DGRAM). Returns fd (-1 on error)",
		ForwardFunc:  "net-udp-open",
	})

	// net-udp-sendto: send UDP datagram to address
	// Args: fd, data str|[]byte, n i64, host str, port i64
	// Returns: written i64 (bytes sent, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-udp-sendto",
		Params:       []parser.Type{parser.TypeFd, parser.TypeStr, parser.TypeI64, parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Send UDP datagram to host:port. Returns bytes sent (-1 on error)",
		ForwardFunc:  "net-udp-sendto",
	})

	// net-udp-recvfrom: receive UDP datagram
	// Args: fd, buf str|[]byte, n i64
	// Returns: read-n i64 (bytes received, -1 on error, 0 on timeout/closed)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-udp-recvfrom",
		Params:       []parser.Type{parser.TypeFd, parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Receive UDP datagram. Returns bytes received (-1 on error, 0 on timeout)",
		ForwardFunc:  "net-udp-recvfrom",
	})

	// net-set-recv-timeout: set socket recv timeout (SO_RCVTIMEO)
	// Args: fd, timeout-ms i64
	// Returns: ok i64 (0=success, -1=error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-set-recv-timeout",
		Params:       []parser.Type{parser.TypeFd, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Set socket recv timeout in milliseconds. Returns 0 on success, -1 on error",
		ForwardFunc:  "net-set-recv-timeout",
	})

	// unix-listen: create Unix domain listening socket
	// Performs: unlink(path) + socket(AF_UNIX, SOCK_STREAM, 0) + bind + listen
	// Args: path str (socket file path)
	// Returns: fd (socket fd, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "unix-listen",
		Params:       []parser.Type{parser.TypeStr},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Create Unix domain listening socket. Returns fd (-1 on error)",
		ForwardFunc:  "unix-listen",
	})

	// unix-dial: connect to Unix domain socket
	// Performs: socket(AF_UNIX, SOCK_STREAM, 0) + connect
	// Args: path str (socket file path)
	// Returns: fd (socket fd, -1 on error)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "unix-dial",
		Params:       []parser.Type{parser.TypeStr},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Connect to Unix domain socket. Returns fd (-1 on error)",
		ForwardFunc:  "unix-dial",
	})

	// net-icmp-open: create an ICMP socket for ping
	// macOS / Linux: socket(AF_INET, SOCK_DGRAM, IPPROTO_ICMP) — unprivileged
	//                (Linux: ping socket gated by net.ipv4.ping_group_range)
	// Other:         SOCK_RAW (needs CAP_NET_RAW / admin)
	// Returns: fd (-1 on error)
	// Use net-udp-sendto / net-udp-recvfrom for I/O (port=0).
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "net-icmp-open",
		Params:       []parser.Type{},
		Return:       []parser.Type{parser.TypeFd},
		Doc:          "Create ICMP socket for ping. Returns fd (-1 on error; macOS/Linux use an unprivileged SOCK_DGRAM ping socket)",
		ForwardFunc:  "net-icmp-open",
	})

	// win-wsa-startup: initialize Winsock 2.2 on Windows (WSAStartup)
	// Args: none
	// Returns: ok bool (true on success)
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "win-wsa-startup",
		Params:       []parser.Type{},
		Return:       []parser.Type{parser.TypeBool},
		Doc:          "Initialize Winsock 2.2 on Windows (WSAStartup). Returns true on success",
		ForwardFunc:  "win-wsa-startup",
	})

	// net-socketpair: create a connected pair of AF_UNIX stream sockets
	// Performs: socketpair(AF_UNIX, SOCK_STREAM, 0, sv)
	// Args: none
	// Returns: (a, b) fds; both -1 on error
	//
	// Why a socketpair and not two pipes: a pipe pair is unidirectional, so a
	// full-duplex link needs four fds and two poll entries per peer. A
	// socketpair gives one fd per direction with a single fd per end, and it
	// also carries SCM_RIGHTS later if handles ever need to be passed.
	//
	// MethodName has NO `net-` prefix on purpose: it must match the std
	// declaration `net.socketpair` verbatim (the merge rebuilds `#{buildin}`
	// entries from this registry, so a mismatched name silently disappears from
	// the merged program and every call reports "module has no top-level
	// function"). ForwardFunc keeps the prefix because it is only a dispatch
	// key inside MIR.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "socketpair",
		Params:       []parser.Type{},
		Return:       []parser.Type{parser.TypeFd, parser.TypeFd},
		Doc:          "Create a connected pair of AF_UNIX stream sockets. Returns (a, b); both -1 on error",
		ForwardFunc:  "net-socketpair",
	})

	// net-socketpair-dgram: the SOCK_DGRAM variant of the above.
	// Performs: socketpair(AF_UNIX, SOCK_DGRAM, 0, sv)
	//
	// Why a second name instead of a flag on the first: the socket TYPE is not a
	// tuning knob, it decides whether message boundaries exist at all. On a
	// stream pair a message is a convention the two ends must agree on (the wire
	// format's length prefix exists precisely because of that); on a datagram
	// pair one write IS one message, and — the reason this exists — when several
	// processes read the SAME fd, the kernel hands each datagram to exactly one
	// of them. That is the whole implementation of a work-queue race.
	//
	// A stream pair shared by several readers cannot do that: two readers may
	// each take half of one write.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "socketpair-dgram",
		Params:       []parser.Type{},
		Return:       []parser.Type{parser.TypeFd, parser.TypeFd},
		Doc:          "Create a connected pair of AF_UNIX datagram sockets (one write = one message, exactly-one-reader delivery). Returns (a, b); both -1 on error",
		ForwardFunc:  "net-socketpair-dgram",
	})

	// net-poll: wait until at least one fd is ready for its requested events
	// Performs: poll(pollfd[], nfds, timeout)
	// Args: fds []i64, events []i64, timeout-ms i64
	// Returns: (idx, revents)
	//
	// idx is the INDEX into fds (-1 timeout, -2 error / length mismatch), not
	// the fd itself: the caller almost always maps the ready entry back onto its
	// own table, and an index survives duplicate fds while a value would not.
	//
	// events is PER FD, not one mask for the whole call. An actor loop waits for
	// POLLIN on every link but for POLLOUT only on the links with a pending
	// outbound queue; a uniform mask would attach POLLOUT to idle links, which
	// are writable essentially always, so poll would return immediately and the
	// loop would spin at 100% CPU.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "poll",
		Params:       []parser.Type{&parser.SliceType{Elem: parser.TypeI64}, &parser.SliceType{Elem: parser.TypeI64}, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64, parser.TypeI64},
		Doc:          "Wait until at least one fd is ready for its requested events. Returns (idx, revents); idx -1 = timeout, -2 = error or fds/events length mismatch",
		ForwardFunc:  "net-poll",
	})

	// net-send-nb: non-blocking send
	// Performs: send(fd, buf, n, MSG_DONTWAIT)
	// Args: fd fd, data str, n i64
	// Returns: written i64 (>=0 bytes, -1 hard error, -2 would block)
	//
	// -2 separates "try again after POLLOUT" from "the peer is gone". A blocking
	// send here would stall the whole event loop on a full socket buffer, which
	// is exactly how a forwarding actor deadlocks against its own reply.
	BuiltinMethodList = append(BuiltinMethodList, BuiltinMethod{
		ReceiverType: ReceiverGlobal,
		MethodName:   "send-nb",
		Params:       []parser.Type{parser.TypeFd, parser.TypeStr, parser.TypeI64},
		Return:       []parser.Type{parser.TypeI64},
		Doc:          "Non-blocking send. Returns bytes written, -1 hard error, -2 would block (retry after POLLOUT)",
		ForwardFunc:  "net-send-nb",
	})
}
