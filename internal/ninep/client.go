package ninep

import (
	"errors"
	"fmt"
	"net"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// RTTMetrics captures measured round-trip latency and exact binary wire bytes for a 9P operation.
type RTTMetrics struct {
	DurationUs float64 `json:"rtt_us"`
	WireBytes  int     `json:"wire_bytes"`
}

// RTTObserver receives every client-side 9P operation measurement.
type RTTObserver func(op, p string, metrics RTTMetrics)

// Client is a real binary 9P2000.L AF_UNIX UDS client.
type Client struct {
	sockPath string
	observer RTTObserver

	mu      sync.Mutex
	conn    net.Conn
	msize   uint32
	rootFid uint32
	nextFid uint32
	nextTag uint16
}

// Dial connects to a 9P2000.L Unix domain socket and completes Tversion + Tattach.
func Dial(sockPath string, observer RTTObserver) (*Client, error) {
	c := &Client{
		sockPath: sockPath,
		observer: observer,
		msize:    DefaultMSize,
		rootFid:  1,
		nextFid:  2,
		nextTag:  1,
	}
	if err := c.connectLocked(); err != nil {
		return nil, err
	}
	return c, nil
}

// Close closes the underlying UDS connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		err := c.conn.Close()
		c.conn = nil
		return err
	}
	return nil
}

func (c *Client) connectLocked() error {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	conn, err := net.DialTimeout("unix", c.sockPath, 2*time.Second)
	if err != nil {
		return err
	}
	c.conn = conn
	c.msize = DefaultMSize
	c.rootFid = 1
	c.nextFid = 2
	c.nextTag = 1

	// Tversion
	respType, respBody, _, err := c.roundTripRawLocked(MsgTversion, NoTag, encodeTversion(DefaultMSize, Version9P2000L))
	if err != nil {
		_ = c.conn.Close()
		c.conn = nil
		return err
	}
	if respType != MsgRversion {
		_ = c.conn.Close()
		c.conn = nil
		return fmt.Errorf("expected Rversion, got %d", respType)
	}
	negMSize, negVer, err := decodeRversion(respBody)
	if err != nil {
		_ = c.conn.Close()
		c.conn = nil
		return err
	}
	if negVer == "unknown" {
		_ = c.conn.Close()
		c.conn = nil
		return errors.New("9P server rejected version 9P2000.L")
	}
	c.msize = negMSize

	// Tattach
	tag := c.allocTagLocked()
	respType, respBody, _, err = c.roundTripRawLocked(MsgTattach, tag, encodeTattach(c.rootFid, NoFid, "human", "", 0))
	if err != nil {
		_ = c.conn.Close()
		c.conn = nil
		return err
	}
	if respType != MsgRattach {
		_ = c.conn.Close()
		c.conn = nil
		return decodeErrFrame(respType, respBody)
	}
	if _, err := decodeRattach(respBody); err != nil {
		_ = c.conn.Close()
		c.conn = nil
		return err
	}
	return nil
}

func (c *Client) allocTagLocked() uint16 {
	t := c.nextTag
	c.nextTag++
	if c.nextTag == NoTag || c.nextTag == 0 {
		c.nextTag = 1
	}
	return t
}

func (c *Client) allocFidLocked() uint32 {
	f := c.nextFid
	c.nextFid++
	if c.nextFid == NoFid || c.nextFid <= c.rootFid {
		c.nextFid = c.rootFid + 1
	}
	return f
}

func (c *Client) roundTripRawLocked(msgType uint8, tag uint16, body []byte) (uint8, []byte, int, error) {
	if c.conn == nil {
		return 0, nil, 0, net.ErrClosed
	}
	_ = c.conn.SetDeadline(time.Now().Add(5 * time.Second))
	tx, err := WriteFrame(c.conn, msgType, tag, body)
	if err != nil {
		return 0, nil, tx, err
	}
	rType, rTag, rBody, rx, err := ReadFrame(c.conn, c.msize)
	if err != nil {
		return 0, nil, tx + rx, err
	}
	if rTag != tag {
		return 0, nil, tx + rx, fmt.Errorf("9P tag mismatch: sent %d, got %d", tag, rTag)
	}
	return rType, rBody, tx + rx, nil
}

func (c *Client) ensureConnLocked() error {
	if c.conn == nil {
		return c.connectLocked()
	}
	return nil
}

func (c *Client) walkLocked(p string) (uint32, Qid, int, error) {
	cp := CleanPath(p)
	var parts []string
	if cp != "/" {
		parts = strings.Split(strings.TrimPrefix(cp, "/"), "/")
	}
	newFid := c.allocFidLocked()
	body, err := encodeTwalk(c.rootFid, newFid, parts)
	if err != nil {
		return 0, Qid{}, 0, err
	}
	respType, respBody, wireBytes, err := c.roundTripRawLocked(MsgTwalk, c.allocTagLocked(), body)
	if err != nil {
		return 0, Qid{}, wireBytes, err
	}
	if respType != MsgRwalk {
		return 0, Qid{}, wireBytes, decodeErrFrame(respType, respBody)
	}
	wqids, err := decodeRwalk(respBody)
	if err != nil {
		return 0, Qid{}, wireBytes, err
	}
	if len(wqids) != len(parts) {
		return 0, Qid{}, wireBytes, ErrNotFound
	}
	var q Qid
	if len(wqids) > 0 {
		q = wqids[len(wqids)-1]
	} else {
		q = Qid{Type: QTDIR, Version: 1, Path: QidPath("/")}
	}
	return newFid, q, wireBytes, nil
}

func (c *Client) clunkLocked(fid uint32) int {
	_, _, wireBytes, _ := c.roundTripRawLocked(MsgTclunk, c.allocTagLocked(), encodeFidOnly(fid))
	return wireBytes
}

func (c *Client) withReconnect(op, p string, fn func() (RTTMetrics, error)) (RTTMetrics, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureConnLocked(); err != nil {
		return RTTMetrics{}, err
	}
	m, err := fn()
	if err != nil && isTransportErr(err) {
		if rErr := c.connectLocked(); rErr == nil {
			m, err = fn()
		}
	}
	if err == nil && c.observer != nil {
		c.observer(op, CleanPath(p), m)
	}
	return m, err
}

func isTransportErr(err error) bool {
	var we *WireError
	if errors.As(err, &we) {
		return false
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrReadOnly) || errors.Is(err, ErrIsDir) || errors.Is(err, ErrNotDir) {
		return false
	}
	return true
}

// Stat fetches file/directory metadata via Twalk + Tstat/Tgetattr + Tclunk.
func (c *Client) Stat(p string) (NodeMeta, RTTMetrics, error) {
	var out NodeMeta
	cp := CleanPath(p)
	metrics, err := c.withReconnect("stat", cp, func() (RTTMetrics, error) {
		start := time.Now()
		totalWire := 0

		fid, q, wb, err := c.walkLocked(cp)
		totalWire += wb
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		defer func() {
			totalWire += c.clunkLocked(fid)
		}()

		respType, respBody, wb2, err := c.roundTripRawLocked(MsgTgetattr, c.allocTagLocked(), encodeTgetattr(fid, 0x7FF))
		totalWire += wb2
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if respType != MsgRgetattr {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(respType, respBody)
		}
		ga, err := decodeRgetattr(respBody)
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		name := path.Base(cp)
		if cp == "/" {
			name = "/"
		}
		isDir := (ga.Mode&SIFDIR) != 0 || (q.Type&QTDIR) != 0
		out = NodeMeta{
			Path:     cp,
			Name:     name,
			IsDir:    isDir,
			Writable: !isDir && (ga.Mode&0o200) != 0,
			Mode:     ga.Mode,
			Qid:      ga.Qid,
			Size:     ga.Size,
			Mtime:    time.Unix(int64(ga.MtimeSec), int64(ga.MtimeNsec)),
		}
		return RTTMetrics{
			DurationUs: float64(time.Since(start).Nanoseconds()) / 1000.0,
			WireBytes:  totalWire,
		}, nil
	})
	return out, metrics, err
}

// List reads directory entries via Twalk + Tlopen + Treaddir + Tclunk.
func (c *Client) List(p string) ([]NodeMeta, RTTMetrics, error) {
	var out []NodeMeta
	cp := CleanPath(p)
	metrics, err := c.withReconnect("ls", cp, func() (RTTMetrics, error) {
		start := time.Now()
		totalWire := 0

		fid, _, wb, err := c.walkLocked(cp)
		totalWire += wb
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		defer func() {
			totalWire += c.clunkLocked(fid)
		}()

		respType, respBody, wb2, err := c.roundTripRawLocked(MsgTlopen, c.allocTagLocked(), encodeTlopen(fid, OREAD))
		totalWire += wb2
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if respType != MsgRlopen {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(respType, respBody)
		}
		_, iounit, err := decodeRopen(respBody)
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if iounit == 0 {
			iounit = c.msize - IOHeaderSize
		}

		var offset uint64
		var entries []DirEntry
		for {
			rt, rb, wb3, err := c.roundTripRawLocked(MsgTreaddir, c.allocTagLocked(), encodeTread(fid, offset, iounit))
			totalWire += wb3
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			if rt != MsgRreaddir {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(rt, rb)
			}
			raw, err := decodeRread(rb)
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			if len(raw) == 0 {
				break
			}
			batch, err := DecodeDirEntries(raw)
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			if len(batch) == 0 {
				break
			}
			entries = append(entries, batch...)
			offset = batch[len(batch)-1].Offset
		}

		out = make([]NodeMeta, 0, len(entries))
		for _, e := range entries {
			childPath := JoinWalk(cp, e.Name)
			isDir := e.Type == DTDIR || (e.Qid.Type&QTDIR) != 0
			out = append(out, NodeMeta{
				Path:  childPath,
				Name:  e.Name,
				IsDir: isDir,
				Qid:   e.Qid,
			})
		}
		return RTTMetrics{
			DurationUs: float64(time.Since(start).Nanoseconds()) / 1000.0,
			WireBytes:  totalWire,
		}, nil
	})
	return out, metrics, err
}

// Read retrieves the complete file payload over real 9P2000.L Twalk + Topen + Tread + Tclunk frames.
func (c *Client) Read(p string) ([]byte, RTTMetrics, error) {
	var out []byte
	cp := CleanPath(p)
	metrics, err := c.withReconnect("read", cp, func() (RTTMetrics, error) {
		start := time.Now()
		totalWire := 0

		fid, _, wb, err := c.walkLocked(cp)
		totalWire += wb
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		defer func() {
			totalWire += c.clunkLocked(fid)
		}()

		respType, respBody, wb2, err := c.roundTripRawLocked(MsgTopen, c.allocTagLocked(), encodeTopen(fid, uint8(OREAD)))
		totalWire += wb2
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if respType != MsgRopen {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(respType, respBody)
		}
		_, iounit, err := decodeRopen(respBody)
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if iounit == 0 {
			iounit = c.msize - IOHeaderSize
		}

		var buf []byte
		var offset uint64
		for {
			rt, rb, wb3, err := c.roundTripRawLocked(MsgTread, c.allocTagLocked(), encodeTread(fid, offset, iounit))
			totalWire += wb3
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			if rt != MsgRread {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(rt, rb)
			}
			chunk, err := decodeRread(rb)
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			if len(chunk) == 0 {
				break
			}
			buf = append(buf, chunk...)
			offset += uint64(len(chunk))
		}
		out = buf
		return RTTMetrics{
			DurationUs: float64(time.Since(start).Nanoseconds()) / 1000.0,
			WireBytes:  totalWire,
		}, nil
	})
	return out, metrics, err
}

// Write sends data to a writable 9P file via Twalk + Topen + Twrite + Tclunk frames.
func (c *Client) Write(p string, data []byte) (int, RTTMetrics, error) {
	var written int
	cp := CleanPath(p)
	metrics, err := c.withReconnect("write", cp, func() (RTTMetrics, error) {
		start := time.Now()
		totalWire := 0

		fid, _, wb, err := c.walkLocked(cp)
		totalWire += wb
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		defer func() {
			totalWire += c.clunkLocked(fid)
		}()

		respType, respBody, wb2, err := c.roundTripRawLocked(MsgTopen, c.allocTagLocked(), encodeTopen(fid, uint8(OWRITE|OTRUNC)))
		totalWire += wb2
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if respType != MsgRopen {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(respType, respBody)
		}
		_, iounit, err := decodeRopen(respBody)
		if err != nil {
			return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
		}
		if iounit == 0 {
			iounit = c.msize - IOHeaderSize
		}

		offset := uint64(0)
		if len(data) == 0 {
			rt, rb, wb3, err := c.roundTripRawLocked(MsgTwrite, c.allocTagLocked(), encodeTwrite(fid, 0, nil))
			totalWire += wb3
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			if rt != MsgRwrite {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(rt, rb)
			}
			_, err = decodeRwrite(rb)
			if err != nil {
				return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
			}
			written = 0
		} else {
			for int(offset) < len(data) {
				end := int(offset) + int(iounit)
				if end > len(data) {
					end = len(data)
				}
				chunk := data[offset:end]
				rt, rb, wb3, err := c.roundTripRawLocked(MsgTwrite, c.allocTagLocked(), encodeTwrite(fid, offset, chunk))
				totalWire += wb3
				if err != nil {
					return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
				}
				if rt != MsgRwrite {
					return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, decodeErrFrame(rt, rb)
				}
				n, err := decodeRwrite(rb)
				if err != nil {
					return RTTMetrics{DurationUs: float64(time.Since(start).Microseconds()), WireBytes: totalWire}, err
				}
				written += int(n)
				offset += uint64(n)
			}
		}

		return RTTMetrics{
			DurationUs: float64(time.Since(start).Nanoseconds()) / 1000.0,
			WireBytes:  totalWire,
		}, nil
	})
	return written, metrics, err
}

// WalkTree walks the entire namespace starting at root using real 9P List + Stat calls.
func (c *Client) WalkTree(root string) ([]NodeMeta, RTTMetrics, error) {
	start := time.Now()
	totalWire := 0
	var nodes []NodeMeta

	var walk func(dir string) error
	walk = func(dir string) error {
		entries, m, err := c.List(dir)
		totalWire += m.WireBytes
		if err != nil {
			return err
		}
		for _, entry := range entries {
			st, ms, sErr := c.Stat(entry.Path)
			totalWire += ms.WireBytes
			if sErr == nil {
				entry = st
			}
			nodes = append(nodes, entry)
			if entry.IsDir {
				if err := walk(entry.Path); err != nil {
					return err
				}
			}
		}
		return nil
	}

	cp := CleanPath(root)
	if err := walk(cp); err != nil {
		return nil, RTTMetrics{
			DurationUs: float64(time.Since(start).Nanoseconds()) / 1000.0,
			WireBytes:  totalWire,
		}, err
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Path < nodes[j].Path })
	return nodes, RTTMetrics{
		DurationUs: float64(time.Since(start).Nanoseconds()) / 1000.0,
		WireBytes:  totalWire,
	}, nil
}
