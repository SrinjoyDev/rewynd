package otlp

import (
	"io"
	"net"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestGRPCReceiverBoundsMemoryUnderFragmentedDataFrames proves that the OTLP/gRPC
// receiver does not let a client inflate server memory by fragmenting a request
// body across many tiny HTTP/2 DATA frames.
//
// This exercises CVE-2026-84304 / GHSA-vp52-pcj8-j9qc in google.golang.org/grpc
// (the version pinned in core/go.mod). The receiver is the OTLP/gRPC collector
// any instrumented service connects to on :4317; it is unauthenticated. In the
// vulnerable transport, every DATA frame is queued as its own recvMsg in an
// unbounded per-stream receive buffer, so a payload split into 1-byte frames is
// retained with ~60 bytes of bookkeeping per payload byte even though the bytes
// stay within the 65535-byte flow-control window. grpc >= 1.83.1 coalesces the
// small buffers (receive-buffer compaction) so memory tracks the payload size.
//
// Safe behaviour: retaining a 60000-byte body sent as 60000 one-byte frames must
// cost memory of the order of the payload, not tens of times it. The flood is
// held unread by completing one empty unary RPC (so the serving goroutine stops
// reading) and advertising a zero server->client window (so the stream lingers).
//
// Measured: grpc v1.79.2 retains ~3.7 MB (fails); grpc v1.83.1 retains ~0.75 MB
// (passes). The 1.75 MB bound sits ~2x from each.
func TestGRPCReceiverBoundsMemoryUnderFragmentedDataFrames(t *testing.T) {
	const (
		payload     = 60000   // one-byte frames; < 65535 stream flow-control window
		maxRetained = 1750000 // bytes of live heap the flood may add
	)

	// Stand up the real OTLP/gRPC receiver on a loopback listener.
	st, err := store.Open(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewGRPCServer(st)
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()

	conn, fr := dialHTTP2(t, ln.Addr().String())
	defer conn.Close()

	before := liveHeapInUse()
	floodWithOneByteDataFrames(t, fr, 1, payload)
	retained := int64(liveHeapInUse()) - int64(before)

	t.Logf("%d one-byte DATA frames retained %d bytes (%.2f MB) of live heap",
		payload, retained, float64(retained)/(1<<20))
	if retained > maxRetained {
		t.Fatalf("OTLP/gRPC receiver retained %.2f MB for a %d-byte body fragmented into "+
			"one-byte DATA frames (limit %.2f MB): server memory scales with frame count, "+
			"not payload size (CVE-2026-84304)",
			float64(retained)/(1<<20), payload, float64(maxRetained)/(1<<20))
	}
}

// dialHTTP2 opens a raw HTTP/2 connection and completes the handshake. It
// advertises a server->client initial window of 0 so the server can never send
// an RPC response; this keeps a stream's receive side open, and its serving
// goroutine not reading, after the first message completes.
func dialHTTP2(t *testing.T, addr string) (net.Conn, *http2.Framer) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(c, c)
	if err := fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0}); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if sf, ok := f.(*http2.SettingsFrame); ok && !sf.IsAck() {
			_ = fr.WriteSettingsAck()
			break
		}
	}
	c.SetReadDeadline(time.Time{})
	return c, fr
}

// floodWithOneByteDataFrames opens a stream to TraceService/Export, completes
// one empty gRPC message (so the unary RPC finishes and the serving goroutine
// stops reading this stream), then sends `payload` further body bytes as
// one-byte DATA frames. With the reader stalled they pile up unread in the
// per-stream receive buffer, all within its 65535-byte flow-control window.
func floodWithOneByteDataFrames(t *testing.T, fr *http2.Framer, id uint32, payload int) {
	t.Helper()
	var hdr hpackBuf
	enc := hpack.NewEncoder(&hdr)
	for _, kv := range [][2]string{
		{":method", "POST"}, {":scheme", "http"},
		{":path", "/opentelemetry.proto.collector.trace.v1.TraceService/Export"},
		{":authority", "127.0.0.1"}, {"content-type", "application/grpc"}, {"te", "trailers"},
	} {
		_ = enc.WriteField(hpack.HeaderField{Name: kv[0], Value: kv[1]})
	}
	if err := fr.WriteHeaders(http2.HeadersFrameParam{
		StreamID: id, BlockFragment: hdr, EndHeaders: true, EndStream: false,
	}); err != nil {
		t.Fatal(err)
	}
	// One complete, empty gRPC message: 1 flag byte + 4-byte length 0.
	if err := fr.WriteData(id, false, []byte{0, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond) // let the unary handler run and finish

	one := []byte{0}
	for i := 0; i < payload; i++ {
		if err := fr.WriteData(id, false, one); err != nil {
			t.Fatalf("WriteData after %d one-byte frames: %v", i, err)
		}
	}
	time.Sleep(60 * time.Millisecond) // let the server queue every frame
}

// liveHeapInUse returns the in-use heap after collecting garbage, so only live
// (retained) allocations are counted.
func liveHeapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

type hpackBuf []byte

func (b *hpackBuf) Write(p []byte) (int, error) { *b = append(*b, p...); return len(p), nil }
