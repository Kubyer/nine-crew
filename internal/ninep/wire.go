package ninep

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Protocol versions and sentinel constants for 9P2000 / 9P2000.L.
const (
	Version9P2000L = "9P2000.L"
	Version9P2000  = "9P2000"

	NoTag        uint16 = 0xFFFF
	NoFid        uint32 = 0xFFFFFFFF
	DefaultMSize uint32 = 65536
	MaxMSize     uint32 = 16 * 1024 * 1024
	MinMSize     uint32 = 4096
	MaxWName     int    = 16
	IOHeaderSize uint32 = 24
)

// 9P2000.L wire message type opcodes.
const (
	MsgRlerror  uint8 = 7
	MsgTlopen   uint8 = 12
	MsgRlopen   uint8 = 13
	MsgTgetattr uint8 = 24
	MsgRgetattr uint8 = 25
	MsgTreaddir uint8 = 40
	MsgRreaddir uint8 = 41

	MsgTversion uint8 = 100
	MsgRversion uint8 = 101
	MsgTauth    uint8 = 102
	MsgRauth    uint8 = 103
	MsgTattach  uint8 = 104
	MsgRattach  uint8 = 105
	MsgRerror   uint8 = 107
	MsgTflush   uint8 = 108
	MsgRflush   uint8 = 109
	MsgTwalk    uint8 = 110
	MsgRwalk    uint8 = 111
	MsgTopen    uint8 = 112
	MsgRopen    uint8 = 113
	MsgTread    uint8 = 116
	MsgRread    uint8 = 117
	MsgTwrite   uint8 = 118
	MsgRwrite   uint8 = 119
	MsgTclunk   uint8 = 120
	MsgRclunk   uint8 = 121
	MsgTstat    uint8 = 124
	MsgRstat    uint8 = 125
)

// Qid types.
const (
	QTDIR  uint8 = 0x80
	QTFILE uint8 = 0x00
)

// Plan 9 and POSIX mode / dirent constants.
const (
	DMDIR  uint32 = 0x80000000
	SIFDIR uint32 = 0o040000
	SIFREG uint32 = 0o100000

	DTDIR uint8 = 4
	DTREG uint8 = 8
)

// Open mode flags.
const (
	OREAD  uint32 = 0
	OWRITE uint32 = 1
	ORDWR  uint32 = 2
	OEXEC  uint32 = 3
	OTRUNC uint32 = 0x10
)

// POSIX errno codes returned in Rlerror.
const (
	EPERM      uint32 = 1
	ENOENT     uint32 = 2
	EIO        uint32 = 5
	EBADF      uint32 = 9
	EACCES     uint32 = 13
	ENOTDIR    uint32 = 20
	EISDIR     uint32 = 21
	EINVAL     uint32 = 22
	EROFS      uint32 = 30
	EOPNOTSUPP uint32 = 95
)

// Qid uniquely identifies a node in the 9P namespace.
type Qid struct {
	Type    uint8
	Version uint32
	Path    uint64
}

// Stat represents a classic 9P2000 stat record (used by Tstat/Rstat and dir Tread).
type Stat struct {
	Type   uint16
	Dev    uint32
	Qid    Qid
	Mode   uint32
	Atime  uint32
	Mtime  uint32
	Length uint64
	Name   string
	UID    string
	GID    string
	MUID   string
}

// DirEntry represents a 9P2000.L Treaddir entry.
type DirEntry struct {
	Qid    Qid
	Offset uint64
	Type   uint8
	Name   string
}

// WireError wraps a 9P error code and human-readable reason.
type WireError struct {
	Errno   uint32
	Message string
}

func (e *WireError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("9p error (errno %d): %s", e.Errno, e.Message)
	}
	return fmt.Sprintf("9p error (errno %d)", e.Errno)
}

func errnoMessage(code uint32) string {
	switch code {
	case EPERM:
		return "operation not permitted"
	case ENOENT:
		return "no such file or directory"
	case EIO:
		return "input/output error"
	case EBADF:
		return "bad file descriptor"
	case EACCES:
		return "permission denied"
	case ENOTDIR:
		return "not a directory"
	case EISDIR:
		return "is a directory"
	case EINVAL:
		return "invalid argument"
	case EROFS:
		return "read-only file"
	case EOPNOTSUPP:
		return "operation not supported"
	default:
		return fmt.Sprintf("errno %d", code)
	}
}

// ReadFrame reads one complete binary 9P2000.L message frame from r.
// It returns the message type, tag, body bytes (after header), total wire bytes read, and error.
func ReadFrame(r io.Reader, maxSize uint32) (uint8, uint16, []byte, int, error) {
	if maxSize == 0 {
		maxSize = MaxMSize
	}
	var hdr [7]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, nil, 0, err
	}
	totalSize := binary.LittleEndian.Uint32(hdr[0:4])
	if totalSize < 7 || totalSize > maxSize {
		return 0, 0, nil, 7, fmt.Errorf("invalid 9P frame size: %d (max %d)", totalSize, maxSize)
	}
	msgType := hdr[4]
	tag := binary.LittleEndian.Uint16(hdr[5:7])
	bodyLen := int(totalSize) - 7
	body := make([]byte, bodyLen)
	if bodyLen > 0 {
		if _, err := io.ReadFull(r, body); err != nil {
			return 0, 0, nil, 7, err
		}
	}
	return msgType, tag, body, int(totalSize), nil
}

// WriteFrame writes one complete binary 9P2000.L message frame to w.
// It returns the total wire bytes written.
func WriteFrame(w io.Writer, msgType uint8, tag uint16, body []byte) (int, error) {
	total := 7 + len(body)
	frame := make([]byte, total)
	binary.LittleEndian.PutUint32(frame[0:4], uint32(total))
	frame[4] = msgType
	binary.LittleEndian.PutUint16(frame[5:7], tag)
	copy(frame[7:], body)

	written := 0
	for written < total {
		n, err := w.Write(frame[written:])
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return total, nil
}

type bufWriter struct {
	b []byte
}

func (w *bufWriter) u8(v uint8)   { w.b = append(w.b, v) }
func (w *bufWriter) u16(v uint16) { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *bufWriter) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *bufWriter) u64(v uint64) { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *bufWriter) str(s string) {
	if len(s) > 0xFFFF {
		s = s[:0xFFFF]
	}
	w.u16(uint16(len(s)))
	w.b = append(w.b, s...)
}
func (w *bufWriter) qid(q Qid) {
	w.u8(q.Type)
	w.u32(q.Version)
	w.u64(q.Path)
}

type bufReader struct {
	b []byte
}

func (r *bufReader) rem() int { return len(r.b) }

func (r *bufReader) u8() (uint8, error) {
	if len(r.b) < 1 {
		return 0, io.ErrUnexpectedEOF
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v, nil
}

func (r *bufReader) u16() (uint16, error) {
	if len(r.b) < 2 {
		return 0, io.ErrUnexpectedEOF
	}
	v := binary.LittleEndian.Uint16(r.b[:2])
	r.b = r.b[2:]
	return v, nil
}

func (r *bufReader) u32() (uint32, error) {
	if len(r.b) < 4 {
		return 0, io.ErrUnexpectedEOF
	}
	v := binary.LittleEndian.Uint32(r.b[:4])
	r.b = r.b[4:]
	return v, nil
}

func (r *bufReader) u64() (uint64, error) {
	if len(r.b) < 8 {
		return 0, io.ErrUnexpectedEOF
	}
	v := binary.LittleEndian.Uint64(r.b[:8])
	r.b = r.b[8:]
	return v, nil
}

func (r *bufReader) str() (string, error) {
	n, err := r.u16()
	if err != nil {
		return "", err
	}
	if len(r.b) < int(n) {
		return "", io.ErrUnexpectedEOF
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s, nil
}

func (r *bufReader) qid() (Qid, error) {
	t, err := r.u8()
	if err != nil {
		return Qid{}, err
	}
	v, err := r.u32()
	if err != nil {
		return Qid{}, err
	}
	p, err := r.u64()
	if err != nil {
		return Qid{}, err
	}
	return Qid{Type: t, Version: v, Path: p}, nil
}

func (r *bufReader) bytes(n int) ([]byte, error) {
	if n < 0 || len(r.b) < n {
		return nil, io.ErrUnexpectedEOF
	}
	out := make([]byte, n)
	copy(out, r.b[:n])
	r.b = r.b[n:]
	return out, nil
}

// EncodeStat serializes a classic 9P2000 stat record including its 2-byte size prefix.
func EncodeStat(st Stat) []byte {
	var body bufWriter
	body.u16(st.Type)
	body.u32(st.Dev)
	body.qid(st.Qid)
	body.u32(st.Mode)
	body.u32(st.Atime)
	body.u32(st.Mtime)
	body.u64(st.Length)
	body.str(st.Name)
	body.str(st.UID)
	body.str(st.GID)
	body.str(st.MUID)

	var out bufWriter
	out.u16(uint16(len(body.b)))
	out.b = append(out.b, body.b...)
	return out.b
}

// DecodeStat decodes one classic 9P2000 stat record from b.
func DecodeStat(b []byte) (Stat, int, error) {
	r := bufReader{b: b}
	sz, err := r.u16()
	if err != nil {
		return Stat{}, 0, err
	}
	if r.rem() < int(sz) {
		return Stat{}, 0, io.ErrUnexpectedEOF
	}
	sub := bufReader{b: r.b[:sz]}
	var st Stat
	if st.Type, err = sub.u16(); err != nil {
		return Stat{}, 0, err
	}
	if st.Dev, err = sub.u32(); err != nil {
		return Stat{}, 0, err
	}
	if st.Qid, err = sub.qid(); err != nil {
		return Stat{}, 0, err
	}
	if st.Mode, err = sub.u32(); err != nil {
		return Stat{}, 0, err
	}
	if st.Atime, err = sub.u32(); err != nil {
		return Stat{}, 0, err
	}
	if st.Mtime, err = sub.u32(); err != nil {
		return Stat{}, 0, err
	}
	if st.Length, err = sub.u64(); err != nil {
		return Stat{}, 0, err
	}
	if st.Name, err = sub.str(); err != nil {
		return Stat{}, 0, err
	}
	if st.UID, err = sub.str(); err != nil {
		return Stat{}, 0, err
	}
	if st.GID, err = sub.str(); err != nil {
		return Stat{}, 0, err
	}
	if st.MUID, err = sub.str(); err != nil {
		return Stat{}, 0, err
	}
	return st, 2 + int(sz), nil
}

// EncodeDirEntries packs 9P2000.L Treaddir entries starting from offset up to maxBytes.
func EncodeDirEntries(entries []DirEntry, startOffset uint64, maxBytes uint32) []byte {
	var out bufWriter
	for _, e := range entries {
		if e.Offset <= startOffset {
			continue
		}
		var item bufWriter
		item.qid(e.Qid)
		item.u64(e.Offset)
		item.u8(e.Type)
		item.str(e.Name)
		if uint32(len(out.b)+len(item.b)) > maxBytes {
			break
		}
		out.b = append(out.b, item.b...)
	}
	return out.b
}

// DecodeDirEntries unpacks 9P2000.L Rreaddir data bytes into DirEntry records.
func DecodeDirEntries(data []byte) ([]DirEntry, error) {
	r := bufReader{b: data}
	var out []DirEntry
	for r.rem() > 0 {
		q, err := r.qid()
		if err != nil {
			return nil, err
		}
		off, err := r.u64()
		if err != nil {
			return nil, err
		}
		typ, err := r.u8()
		if err != nil {
			return nil, err
		}
		name, err := r.str()
		if err != nil {
			return nil, err
		}
		out = append(out, DirEntry{
			Qid:    q,
			Offset: off,
			Type:   typ,
			Name:   name,
		})
	}
	return out, nil
}

// Message body encoders and decoders.

func encodeTversion(msize uint32, version string) []byte {
	var w bufWriter
	w.u32(msize)
	w.str(version)
	return w.b
}

func decodeTversion(b []byte) (msize uint32, version string, err error) {
	r := bufReader{b: b}
	if msize, err = r.u32(); err != nil {
		return 0, "", err
	}
	if version, err = r.str(); err != nil {
		return 0, "", err
	}
	return msize, version, nil
}

func encodeRversion(msize uint32, version string) []byte {
	return encodeTversion(msize, version)
}

func decodeRversion(b []byte) (msize uint32, version string, err error) {
	return decodeTversion(b)
}

func encodeTattach(fid, afid uint32, uname, aname string, nUname uint32) []byte {
	var w bufWriter
	w.u32(fid)
	w.u32(afid)
	w.str(uname)
	w.str(aname)
	w.u32(nUname)
	return w.b
}

func decodeTattach(b []byte) (fid, afid uint32, uname, aname string, nUname uint32, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	if afid, err = r.u32(); err != nil {
		return
	}
	if uname, err = r.str(); err != nil {
		return
	}
	if aname, err = r.str(); err != nil {
		return
	}
	if r.rem() >= 4 {
		nUname, _ = r.u32()
	}
	return
}

func encodeRattach(q Qid) []byte {
	var w bufWriter
	w.qid(q)
	return w.b
}

func decodeRattach(b []byte) (Qid, error) {
	r := bufReader{b: b}
	return r.qid()
}

func encodeTwalk(fid, newfid uint32, wnames []string) ([]byte, error) {
	if len(wnames) > MaxWName {
		return nil, fmt.Errorf("too many walk names: %d > %d", len(wnames), MaxWName)
	}
	var w bufWriter
	w.u32(fid)
	w.u32(newfid)
	w.u16(uint16(len(wnames)))
	for _, name := range wnames {
		w.str(name)
	}
	return w.b, nil
}

func decodeTwalk(b []byte) (fid, newfid uint32, wnames []string, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	if newfid, err = r.u32(); err != nil {
		return
	}
	nw, err := r.u16()
	if err != nil {
		return
	}
	if int(nw) > MaxWName {
		err = fmt.Errorf("walk path elements exceed %d: %d", MaxWName, nw)
		return
	}
	wnames = make([]string, nw)
	for i := 0; i < int(nw); i++ {
		wnames[i], err = r.str()
		if err != nil {
			return
		}
	}
	return
}

func encodeRwalk(wqids []Qid) []byte {
	var w bufWriter
	w.u16(uint16(len(wqids)))
	for _, q := range wqids {
		w.qid(q)
	}
	return w.b
}

func decodeRwalk(b []byte) ([]Qid, error) {
	r := bufReader{b: b}
	n, err := r.u16()
	if err != nil {
		return nil, err
	}
	if int(n) > MaxWName {
		return nil, errors.New("too many wqids")
	}
	out := make([]Qid, n)
	for i := 0; i < int(n); i++ {
		q, err := r.qid()
		if err != nil {
			return nil, err
		}
		out[i] = q
	}
	return out, nil
}

func encodeTopen(fid uint32, mode uint8) []byte {
	var w bufWriter
	w.u32(fid)
	w.u8(mode)
	return w.b
}

func decodeTopen(b []byte) (fid uint32, mode uint8, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	mode, err = r.u8()
	return
}

func encodeTlopen(fid, flags uint32) []byte {
	var w bufWriter
	w.u32(fid)
	w.u32(flags)
	return w.b
}

func decodeTlopen(b []byte) (fid, flags uint32, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	flags, err = r.u32()
	return
}

func encodeRopen(q Qid, iounit uint32) []byte {
	var w bufWriter
	w.qid(q)
	w.u32(iounit)
	return w.b
}

func decodeRopen(b []byte) (Qid, uint32, error) {
	r := bufReader{b: b}
	q, err := r.qid()
	if err != nil {
		return Qid{}, 0, err
	}
	ioUnit, err := r.u32()
	if err != nil {
		return Qid{}, 0, err
	}
	return q, ioUnit, nil
}

func encodeTread(fid uint32, offset uint64, count uint32) []byte {
	var w bufWriter
	w.u32(fid)
	w.u64(offset)
	w.u32(count)
	return w.b
}

func decodeTread(b []byte) (fid uint32, offset uint64, count uint32, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	if offset, err = r.u64(); err != nil {
		return
	}
	count, err = r.u32()
	return
}

func encodeRread(data []byte) []byte {
	var w bufWriter
	w.u32(uint32(len(data)))
	w.b = append(w.b, data...)
	return w.b
}

func decodeRread(b []byte) ([]byte, error) {
	r := bufReader{b: b}
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	return r.bytes(int(n))
}

func encodeTwrite(fid uint32, offset uint64, data []byte) []byte {
	var w bufWriter
	w.u32(fid)
	w.u64(offset)
	w.u32(uint32(len(data)))
	w.b = append(w.b, data...)
	return w.b
}

func decodeTwrite(b []byte) (fid uint32, offset uint64, data []byte, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	if offset, err = r.u64(); err != nil {
		return
	}
	n, err := r.u32()
	if err != nil {
		return
	}
	data, err = r.bytes(int(n))
	return
}

func encodeRwrite(count uint32) []byte {
	var w bufWriter
	w.u32(count)
	return w.b
}

func decodeRwrite(b []byte) (uint32, error) {
	r := bufReader{b: b}
	return r.u32()
}

func encodeFidOnly(fid uint32) []byte {
	var w bufWriter
	w.u32(fid)
	return w.b
}

func decodeFidOnly(b []byte) (uint32, error) {
	r := bufReader{b: b}
	return r.u32()
}

func encodeRstat(st Stat) []byte {
	encoded := EncodeStat(st)
	var w bufWriter
	w.u16(uint16(len(encoded)))
	w.b = append(w.b, encoded...)
	return w.b
}

func decodeRstat(b []byte) (Stat, error) {
	r := bufReader{b: b}
	n, err := r.u16()
	if err != nil {
		return Stat{}, err
	}
	raw, err := r.bytes(int(n))
	if err != nil {
		return Stat{}, err
	}
	st, _, err := DecodeStat(raw)
	return st, err
}

func encodeTgetattr(fid uint32, reqMask uint64) []byte {
	var w bufWriter
	w.u32(fid)
	w.u64(reqMask)
	return w.b
}

func decodeTgetattr(b []byte) (fid uint32, reqMask uint64, err error) {
	r := bufReader{b: b}
	if fid, err = r.u32(); err != nil {
		return
	}
	reqMask, err = r.u64()
	return
}

// GetattrResult models the 9P2000.L Rgetattr payload.
type GetattrResult struct {
	Valid       uint64
	Qid         Qid
	Mode        uint32
	UID         uint32
	GID         uint32
	NLink       uint64
	RDev        uint64
	Size        uint64
	BlkSize     uint64
	Blocks      uint64
	AtimeSec    uint64
	AtimeNsec   uint64
	MtimeSec    uint64
	MtimeNsec   uint64
	CtimeSec    uint64
	CtimeNsec   uint64
	BtimeSec    uint64
	BtimeNsec   uint64
	Gen         uint64
	DataVersion uint64
}

func encodeRgetattr(g GetattrResult) []byte {
	var w bufWriter
	w.u64(g.Valid)
	w.qid(g.Qid)
	w.u32(g.Mode)
	w.u32(g.UID)
	w.u32(g.GID)
	w.u64(g.NLink)
	w.u64(g.RDev)
	w.u64(g.Size)
	w.u64(g.BlkSize)
	w.u64(g.Blocks)
	w.u64(g.AtimeSec)
	w.u64(g.AtimeNsec)
	w.u64(g.MtimeSec)
	w.u64(g.MtimeNsec)
	w.u64(g.CtimeSec)
	w.u64(g.CtimeNsec)
	w.u64(g.BtimeSec)
	w.u64(g.BtimeNsec)
	w.u64(g.Gen)
	w.u64(g.DataVersion)
	return w.b
}

func decodeRgetattr(b []byte) (GetattrResult, error) {
	r := bufReader{b: b}
	var g GetattrResult
	var err error
	if g.Valid, err = r.u64(); err != nil {
		return g, err
	}
	if g.Qid, err = r.qid(); err != nil {
		return g, err
	}
	if g.Mode, err = r.u32(); err != nil {
		return g, err
	}
	if g.UID, err = r.u32(); err != nil {
		return g, err
	}
	if g.GID, err = r.u32(); err != nil {
		return g, err
	}
	if g.NLink, err = r.u64(); err != nil {
		return g, err
	}
	if g.RDev, err = r.u64(); err != nil {
		return g, err
	}
	if g.Size, err = r.u64(); err != nil {
		return g, err
	}
	if g.BlkSize, err = r.u64(); err != nil {
		return g, err
	}
	if g.Blocks, err = r.u64(); err != nil {
		return g, err
	}
	if g.AtimeSec, err = r.u64(); err != nil {
		return g, err
	}
	if g.AtimeNsec, err = r.u64(); err != nil {
		return g, err
	}
	if g.MtimeSec, err = r.u64(); err != nil {
		return g, err
	}
	if g.MtimeNsec, err = r.u64(); err != nil {
		return g, err
	}
	if g.CtimeSec, err = r.u64(); err != nil {
		return g, err
	}
	if g.CtimeNsec, err = r.u64(); err != nil {
		return g, err
	}
	if g.BtimeSec, err = r.u64(); err != nil {
		return g, err
	}
	if g.BtimeNsec, err = r.u64(); err != nil {
		return g, err
	}
	if g.Gen, err = r.u64(); err != nil {
		return g, err
	}
	if g.DataVersion, err = r.u64(); err != nil {
		return g, err
	}
	return g, nil
}

func encodeRlerror(ecode uint32) []byte {
	var w bufWriter
	w.u32(ecode)
	return w.b
}

func decodeRlerror(b []byte) (uint32, error) {
	r := bufReader{b: b}
	return r.u32()
}

func encodeRerror(ename string) []byte {
	var w bufWriter
	w.str(ename)
	return w.b
}

func decodeRerror(b []byte) (string, error) {
	r := bufReader{b: b}
	return r.str()
}

func decodeErrFrame(msgType uint8, body []byte) error {
	switch msgType {
	case MsgRlerror:
		code, err := decodeRlerror(body)
		if err != nil {
			return err
		}
		return &WireError{Errno: code, Message: errnoMessage(code)}
	case MsgRerror:
		msg, err := decodeRerror(body)
		if err != nil {
			return err
		}
		return &WireError{Errno: EIO, Message: msg}
	default:
		return fmt.Errorf("unexpected 9P error message type %d", msgType)
	}
}

// QidPath computes a deterministic 64-bit FNV-1a Qid path for a clean POSIX path.
func QidPath(cleanPath string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(cleanPath); i++ {
		h ^= uint64(cleanPath[i])
		h *= prime64
	}
	return h
}

// EqualBytes avoids importing bytes unnecessarily elsewhere; helper for tests.
func EqualBytes(a, b []byte) bool {
	return bytes.Equal(a, b)
}
