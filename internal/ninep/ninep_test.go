package ninep

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWireCodecRoundtrip(t *testing.T) {
	var buf bytes.Buffer
	body, err := encodeTwalk(1, 2, []string{"agents", "kiro-worker-1", "status"})
	if err != nil {
		t.Fatalf("encodeTwalk: %v", err)
	}
	n, err := WriteFrame(&buf, MsgTwalk, 42, body)
	if err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	if n != 7+len(body) {
		t.Fatalf("expected wire bytes %d, got %d", 7+len(body), n)
	}
	mt, tag, decBody, rx, err := ReadFrame(&buf, DefaultMSize)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if mt != MsgTwalk || tag != 42 || rx != n {
		t.Fatalf("frame mismatch: type=%d tag=%d rx=%d", mt, tag, rx)
	}
	fid, newfid, wnames, err := decodeTwalk(decBody)
	if err != nil {
		t.Fatalf("decodeTwalk: %v", err)
	}
	if fid != 1 || newfid != 2 || len(wnames) != 3 || wnames[1] != "kiro-worker-1" {
		t.Fatalf("decoded twalk mismatch: %d %d %v", fid, newfid, wnames)
	}

	st := Stat{
		Qid:    Qid{Type: QTFILE, Version: 3, Path: 999},
		Mode:   0o644,
		Length: 123,
		Name:   "ctl",
		UID:    "9crew",
		GID:    "9crew",
		MUID:   "9crew",
	}
	encSt := EncodeStat(st)
	decSt, used, err := DecodeStat(encSt)
	if err != nil {
		t.Fatalf("DecodeStat: %v", err)
	}
	if used != len(encSt) || decSt.Name != "ctl" || decSt.Length != 123 || decSt.Qid != st.Qid {
		t.Fatalf("stat mismatch: %+v", decSt)
	}
}

func TestUnix9PServerAndClient(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "9crew-9p-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)
	sock := filepath.Join(tmpDir, "test.sock")

	tree := NewMemoryTree()
	tree.SetFile("/agents/kiro-worker-1/status", []byte(`{"status":"idle"}`), false)
	tree.SetFile("/agents/kiro-worker-1/ctl", []byte("ready"), true)
	bigPayload := bytes.Repeat([]byte("0123456789abcdef"), 6000) // ~96 KB (> 64KB msize)
	tree.SetFile("/otel/summary", bigPayload, false)

	var srvMu sync.Mutex
	var srvOps int
	srv := NewServer(tree, func(op, p string, dur time.Duration, wireBytes int) {
		srvMu.Lock()
		srvOps++
		srvMu.Unlock()
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeUnix(ctx, sock)
	}()

	// Wait for socket to be dialable.
	var client *Client
	for i := 0; i < 40; i++ {
		client, err = Dial(sock, nil)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer client.Close()

	// List root and nested dirs
	rootEntries, _, err := client.List("/")
	if err != nil {
		t.Fatalf("List(/): %v", err)
	}
	if len(rootEntries) != 2 {
		t.Fatalf("expected 2 root entries, got %d: %+v", len(rootEntries), rootEntries)
	}

	// Read small file
	got, rtt, err := client.Read("/agents/kiro-worker-1/status")
	if err != nil {
		t.Fatalf("Read status: %v", err)
	}
	if string(got) != `{"status":"idle"}` {
		t.Fatalf("unexpected status content: %q", string(got))
	}
	if rtt.WireBytes <= 0 || rtt.DurationUs <= 0 {
		t.Fatalf("expected positive RTT metrics, got %+v", rtt)
	}

	// Multi-chunk read (> msize)
	gotBig, _, err := client.Read("/otel/summary")
	if err != nil {
		t.Fatalf("Read big: %v", err)
	}
	if !bytes.Equal(gotBig, bigPayload) {
		t.Fatalf("big read mismatch: got %d bytes, want %d", len(gotBig), len(bigPayload))
	}

	// Write to writable ctl file
	n, _, err := client.Write("/agents/kiro-worker-1/ctl", []byte("halt"))
	if err != nil {
		t.Fatalf("Write ctl: %v", err)
	}
	if n != 4 {
		t.Fatalf("expected 4 written bytes, got %d", n)
	}
	after, _, err := client.Read("/agents/kiro-worker-1/ctl")
	if err != nil || string(after) != "halt" {
		t.Fatalf("expected ctl=halt, got %q (err=%v)", string(after), err)
	}

	// Read-only enforcement
	if _, _, err := client.Write("/agents/kiro-worker-1/status", []byte("x")); err == nil {
		t.Fatalf("expected write to read-only status to fail")
	}

	// WalkTree
	nodes, _, err := client.WalkTree("/")
	if err != nil {
		t.Fatalf("WalkTree: %v", err)
	}
	if len(nodes) < 5 {
		t.Fatalf("expected full tree nodes, got %d", len(nodes))
	}

	// Classic 9P Tstat + directory Tread smoke check
	rawConn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("raw dial: %v", err)
	}
	defer rawConn.Close()
	_, _ = WriteFrame(rawConn, MsgTversion, NoTag, encodeTversion(DefaultMSize, Version9P2000L))
	_, _, _, _, _ = ReadFrame(rawConn, DefaultMSize)
	_, _ = WriteFrame(rawConn, MsgTattach, 1, encodeTattach(1, NoFid, "u", "", 0))
	_, _, _, _, _ = ReadFrame(rawConn, DefaultMSize)
	b, _ := encodeTwalk(1, 2, []string{"agents"})
	_, _ = WriteFrame(rawConn, MsgTwalk, 2, b)
	_, _, _, _, _ = ReadFrame(rawConn, DefaultMSize)
	_, _ = WriteFrame(rawConn, MsgTstat, 3, encodeFidOnly(2))
	mt, _, rb, _, err := ReadFrame(rawConn, DefaultMSize)
	if err != nil || mt != MsgRstat {
		t.Fatalf("Tstat failed: mt=%d err=%v", mt, err)
	}
	st, err := decodeRstat(rb)
	if err != nil || st.Name != "agents" {
		t.Fatalf("decodeRstat mismatch: %+v err=%v", st, err)
	}

	// Concurrent client reads under -race
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c, dErr := Dial(sock, nil)
			if dErr != nil {
				t.Errorf("worker %d dial: %v", id, dErr)
				return
			}
			defer c.Close()
			for j := 0; j < 10; j++ {
				if _, _, rErr := c.Read("/agents/kiro-worker-1/status"); rErr != nil {
					t.Errorf("worker %d read %d: %v", id, j, rErr)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	cancel()
	if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("ServeUnix exit error: %v", err)
	}
	srvMu.Lock()
	ops := srvOps
	srvMu.Unlock()
	if ops == 0 {
		t.Fatalf("expected server IO observer calls > 0")
	}
	_ = fmt.Sprint(ops)
}
