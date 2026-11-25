package ninep

import (
	"context"
	"errors"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrNotFound / ErrReadOnly / ErrIsDir / ErrNotDir map cleanly to 9P2000.L errno codes.
var (
	ErrNotFound = errors.New("no such file or directory")
	ErrReadOnly = errors.New("read-only file")
	ErrIsDir    = errors.New("is a directory")
	ErrNotDir   = errors.New("not a directory")
	ErrInvalid  = errors.New("invalid argument")
)

// NodeMeta describes a synthetic file or directory in the 9P namespace.
type NodeMeta struct {
	Path     string    `json:"path"`
	Name     string    `json:"name"`
	IsDir    bool      `json:"is_dir"`
	Writable bool      `json:"writable"`
	Mode     uint32    `json:"mode"`
	Qid      Qid       `json:"-"`
	Size     uint64    `json:"size"`
	Mtime    time.Time `json:"-"`
}

// FS is the backing synthetic filesystem interface exposed over 9P2000.L.
type FS interface {
	Stat(p string) (NodeMeta, error)
	List(p string) ([]NodeMeta, error)
	Read(p string) ([]byte, error)
	Write(p string, data []byte) (int, error)
}

// CleanPath normalizes any path into an absolute clean POSIX path starting with "/".
func CleanPath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cp := path.Clean(p)
	if cp == "." || cp == "" {
		return "/"
	}
	return cp
}

// JoinWalk applies a single path component ("." / ".." / child) to a clean path.
func JoinWalk(base, elem string) string {
	base = CleanPath(base)
	switch elem {
	case "", ".":
		return base
	case "..":
		if base == "/" {
			return "/"
		}
		return path.Dir(base)
	default:
		if base == "/" {
			return "/" + elem
		}
		return base + "/" + elem
	}
}

func metaToStat(m NodeMeta) Stat {
	mode := m.Mode
	if mode == 0 {
		if m.IsDir {
			mode = DMDIR | 0o555
		} else if m.Writable {
			mode = 0o644
		} else {
			mode = 0o444
		}
	}
	mtime := uint32(m.Mtime.Unix())
	if m.Mtime.IsZero() {
		mtime = uint32(time.Now().Unix())
	}
	name := m.Name
	if name == "" {
		name = "/"
	}
	return Stat{
		Type:   0,
		Dev:    0,
		Qid:    m.Qid,
		Mode:   mode,
		Atime:  mtime,
		Mtime:  mtime,
		Length: m.Size,
		Name:   name,
		UID:    "9crew",
		GID:    "9crew",
		MUID:   "9crew",
	}
}

func metaToGetattr(m NodeMeta) GetattrResult {
	var posixMode uint32
	if m.IsDir {
		posixMode = SIFDIR | 0o555
	} else if m.Writable {
		posixMode = SIFREG | 0o644
	} else {
		posixMode = SIFREG | 0o444
	}
	sec := uint64(m.Mtime.Unix())
	if m.Mtime.IsZero() {
		sec = uint64(time.Now().Unix())
	}
	nlink := uint64(1)
	if m.IsDir {
		nlink = 2
	}
	return GetattrResult{
		Valid:       0x7FF,
		Qid:         m.Qid,
		Mode:        posixMode,
		UID:         1000,
		GID:         1000,
		NLink:       nlink,
		Size:        m.Size,
		BlkSize:     4096,
		Blocks:      (m.Size + 511) / 512,
		AtimeSec:    sec,
		MtimeSec:    sec,
		CtimeSec:    sec,
		BtimeSec:    sec,
		Gen:         1,
		DataVersion: uint64(m.Qid.Version),
	}
}

func mapFSError(err error) uint32 {
	if err == nil {
		return 0
	}
	var we *WireError
	if errors.As(err, &we) {
		return we.Errno
	}
	switch {
	case errors.Is(err, ErrNotFound):
		return ENOENT
	case errors.Is(err, ErrReadOnly):
		return EROFS
	case errors.Is(err, ErrIsDir):
		return EISDIR
	case errors.Is(err, ErrNotDir):
		return ENOTDIR
	case errors.Is(err, ErrInvalid):
		return EINVAL
	default:
		return EIO
	}
}

// IOObserver records server-side 9P operation durations and wire byte counts.
type IOObserver func(op, p string, dur time.Duration, wireBytes int)

// Server implements a concurrent binary 9P2000.L server over net.Listener / AF_UNIX UDS.
type Server struct {
	fs       FS
	observer IOObserver

	mu        sync.Mutex
	listeners []net.Listener
}

// NewServer constructs a 9P2000.L wire server backed by fs.
func NewServer(fs FS, observer IOObserver) *Server {
	return &Server{
		fs:       fs,
		observer: observer,
	}
}

// ServeUnix binds sockPath (removing any stale socket first) and serves 9P2000.L until ctx is canceled.
func (s *Server) ServeUnix(ctx context.Context, sockPath string) error {
	if sockPath == "" {
		return errors.New("empty unix socket path")
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	_ = os.Chmod(sockPath, 0o600)

	defer func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()
	return s.Serve(ctx, ln)
}

// Serve accepts connections on ln until ctx is canceled.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	s.listeners = append(s.listeners, ln)
	s.mu.Unlock()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				wg.Wait()
				return nil
			}
			continue
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			s.handleConn(ctx, c)
		}(conn)
	}
}

type serverFid struct {
	path     string
	isDir    bool
	writable bool
	opened   bool
	openMode uint32
	readSnap []byte
	dirSnap  []NodeMeta
	writeBuf []byte
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	var (
		stateMu sync.Mutex
		writeMu sync.Mutex
		msize   uint32 = DefaultMSize
		version        = Version9P2000L
		fids           = make(map[uint32]*serverFid)
	)

	sendReply := func(msgType uint8, tag uint16, body []byte) (int, error) {
		writeMu.Lock()
		defer writeMu.Unlock()
		return WriteFrame(conn, msgType, tag, body)
	}

	sendErr := func(tag uint16, useLegacyErr bool, err error) (int, error) {
		if useLegacyErr {
			return sendReply(MsgRerror, tag, encodeRerror(err.Error()))
		}
		return sendReply(MsgRlerror, tag, encodeRlerror(mapFSError(err)))
	}

	for {
		stateMu.Lock()
		maxSz := msize
		stateMu.Unlock()

		msgType, tag, body, rxBytes, err := ReadFrame(conn, maxSz)
		if err != nil {
			return
		}
		opStart := time.Now()

		stateMu.Lock()
		isLegacy := version == Version9P2000
		curMSize := msize
		stateMu.Unlock()

		var (
			opName   string
			opPath   string
			txBytes  int
			writeErr error
		)

		switch msgType {
		case MsgTversion:
			opName = "Tversion"
			reqMSize, reqVer, decErr := decodeTversion(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			if reqMSize < MinMSize {
				reqMSize = MinMSize
			}
			if reqMSize > MaxMSize {
				reqMSize = MaxMSize
			}
			negVer := Version9P2000L
			if reqVer == Version9P2000 {
				negVer = Version9P2000
			} else if reqVer != Version9P2000L && !strings.HasPrefix(reqVer, "9P2000") {
				negVer = "unknown"
			}
			stateMu.Lock()
			msize = reqMSize
			if negVer != "unknown" {
				version = negVer
			}
			fids = make(map[uint32]*serverFid)
			stateMu.Unlock()
			txBytes, writeErr = sendReply(MsgRversion, tag, encodeRversion(reqMSize, negVer))

		case MsgTauth:
			opName = "Tauth"
			txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EOPNOTSUPP, Message: "authentication not required"})

		case MsgTattach:
			opName = "Tattach"
			fid, _, _, _, _, decErr := decodeTattach(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			meta, statErr := s.fs.Stat("/")
			if statErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, statErr)
				break
			}
			stateMu.Lock()
			fids[fid] = &serverFid{
				path:     "/",
				isDir:    true,
				writable: false,
			}
			stateMu.Unlock()
			opPath = "/"
			txBytes, writeErr = sendReply(MsgRattach, tag, encodeRattach(meta.Qid))

		case MsgTflush:
			opName = "Tflush"
			txBytes, writeErr = sendReply(MsgRflush, tag, nil)

		case MsgTwalk:
			opName = "Twalk"
			fid, newfid, wnames, decErr := decodeTwalk(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			baseFid, ok := fids[fid]
			stateMu.Unlock()
			if !ok {
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			if len(wnames) == 0 {
				stateMu.Lock()
				fids[newfid] = &serverFid{
					path:     baseFid.path,
					isDir:    baseFid.isDir,
					writable: baseFid.writable,
				}
				stateMu.Unlock()
				opPath = baseFid.path
				txBytes, writeErr = sendReply(MsgRwalk, tag, encodeRwalk(nil))
				break
			}

			curPath := baseFid.path
			curDir := baseFid.isDir
			curWritable := baseFid.writable
			wqids := make([]Qid, 0, len(wnames))
			var walkErr error
			for i, elem := range wnames {
				if !curDir {
					if i == 0 {
						walkErr = ErrNotDir
					}
					break
				}
				nextPath := JoinWalk(curPath, elem)
				meta, statErr := s.fs.Stat(nextPath)
				if statErr != nil {
					if i == 0 {
						walkErr = statErr
					}
					break
				}
				curPath = meta.Path
				curDir = meta.IsDir
				curWritable = meta.Writable
				wqids = append(wqids, meta.Qid)
			}
			if walkErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, walkErr)
				break
			}
			if len(wqids) == len(wnames) {
				stateMu.Lock()
				fids[newfid] = &serverFid{
					path:     curPath,
					isDir:    curDir,
					writable: curWritable,
				}
				stateMu.Unlock()
			}
			opPath = curPath
			txBytes, writeErr = sendReply(MsgRwalk, tag, encodeRwalk(wqids))

		case MsgTopen, MsgTlopen:
			isLopen := msgType == MsgTlopen
			if isLopen {
				opName = "Tlopen"
			} else {
				opName = "Topen"
			}
			var fid, mode uint32
			if isLopen {
				fid, mode, err = decodeTlopen(body)
			} else {
				var m8 uint8
				fid, m8, err = decodeTopen(body)
				mode = uint32(m8)
			}
			if err != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			f, ok := fids[fid]
			stateMu.Unlock()
			if !ok {
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			opPath = f.path
			meta, statErr := s.fs.Stat(f.path)
			if statErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, statErr)
				break
			}
			access := mode & 3
			if (access == OWRITE || access == ORDWR) && (meta.IsDir || !meta.Writable) {
				if meta.IsDir {
					txBytes, writeErr = sendErr(tag, isLegacy, ErrIsDir)
				} else {
					txBytes, writeErr = sendErr(tag, isLegacy, ErrReadOnly)
				}
				break
			}
			var snap []byte
			var dirEntries []NodeMeta
			if meta.IsDir {
				entries, listErr := s.fs.List(meta.Path)
				if listErr != nil {
					txBytes, writeErr = sendErr(tag, isLegacy, listErr)
					break
				}
				dirEntries = entries
				var packed []byte
				for _, e := range entries {
					packed = append(packed, EncodeStat(metaToStat(e))...)
				}
				snap = packed
			} else if access == OREAD || access == ORDWR {
				data, readErr := s.fs.Read(meta.Path)
				if readErr != nil {
					txBytes, writeErr = sendErr(tag, isLegacy, readErr)
					break
				}
				snap = data
			}
			stateMu.Lock()
			f.isDir = meta.IsDir
			f.writable = meta.Writable
			f.opened = true
			f.openMode = mode
			f.readSnap = snap
			f.dirSnap = dirEntries
			f.writeBuf = nil
			stateMu.Unlock()

			iounit := curMSize - IOHeaderSize
			if isLopen {
				txBytes, writeErr = sendReply(MsgRlopen, tag, encodeRopen(meta.Qid, iounit))
			} else {
				txBytes, writeErr = sendReply(MsgRopen, tag, encodeRopen(meta.Qid, iounit))
			}

		case MsgTread:
			opName = "Tread"
			fid, offset, count, decErr := decodeTread(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			f, ok := fids[fid]
			if !ok {
				stateMu.Unlock()
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			snap := f.readSnap
			opPath = f.path
			stateMu.Unlock()

			maxPayload := curMSize - IOHeaderSize
			if count > maxPayload {
				count = maxPayload
			}
			if offset >= uint64(len(snap)) {
				txBytes, writeErr = sendReply(MsgRread, tag, encodeRread(nil))
				break
			}
			end := offset + uint64(count)
			if end > uint64(len(snap)) {
				end = uint64(len(snap))
			}
			txBytes, writeErr = sendReply(MsgRread, tag, encodeRread(snap[offset:end]))

		case MsgTreaddir:
			opName = "Treaddir"
			fid, offset, count, decErr := decodeTread(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			f, ok := fids[fid]
			if !ok {
				stateMu.Unlock()
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			isDir := f.isDir
			entries := f.dirSnap
			opPath = f.path
			stateMu.Unlock()

			if !isDir {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrNotDir)
				break
			}
			maxPayload := curMSize - IOHeaderSize
			if count > maxPayload {
				count = maxPayload
			}
			wireEntries := make([]DirEntry, len(entries))
			for i, e := range entries {
				typ := DTREG
				if e.IsDir {
					typ = DTDIR
				}
				wireEntries[i] = DirEntry{
					Qid:    e.Qid,
					Offset: uint64(i + 1),
					Type:   typ,
					Name:   e.Name,
				}
			}
			packed := EncodeDirEntries(wireEntries, offset, count)
			txBytes, writeErr = sendReply(MsgRreaddir, tag, encodeRread(packed))

		case MsgTwrite:
			opName = "Twrite"
			fid, offset, data, decErr := decodeTwrite(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			f, ok := fids[fid]
			if !ok {
				stateMu.Unlock()
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			opPath = f.path
			isDir := f.isDir
			writable := f.writable
			prevBuf := append([]byte(nil), f.writeBuf...)
			stateMu.Unlock()

			if isDir {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrIsDir)
				break
			}
			if !writable {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrReadOnly)
				break
			}
			var fullPayload []byte
			if offset == 0 {
				fullPayload = append([]byte(nil), data...)
			} else {
				end := int(offset) + len(data)
				fullPayload = make([]byte, max(len(prevBuf), end))
				copy(fullPayload, prevBuf)
				copy(fullPayload[offset:], data)
			}
			if _, wErr := s.fs.Write(opPath, fullPayload); wErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, wErr)
				break
			}
			stateMu.Lock()
			f.writeBuf = fullPayload
			stateMu.Unlock()
			txBytes, writeErr = sendReply(MsgRwrite, tag, encodeRwrite(uint32(len(data))))

		case MsgTclunk:
			opName = "Tclunk"
			fid, decErr := decodeFidOnly(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			if f, ok := fids[fid]; ok {
				opPath = f.path
				delete(fids, fid)
			}
			stateMu.Unlock()
			txBytes, writeErr = sendReply(MsgRclunk, tag, nil)

		case MsgTstat:
			opName = "Tstat"
			fid, decErr := decodeFidOnly(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			f, ok := fids[fid]
			stateMu.Unlock()
			if !ok {
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			opPath = f.path
			meta, statErr := s.fs.Stat(f.path)
			if statErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, statErr)
				break
			}
			txBytes, writeErr = sendReply(MsgRstat, tag, encodeRstat(metaToStat(meta)))

		case MsgTgetattr:
			opName = "Tgetattr"
			fid, _, decErr := decodeTgetattr(body)
			if decErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, ErrInvalid)
				break
			}
			stateMu.Lock()
			f, ok := fids[fid]
			stateMu.Unlock()
			if !ok {
				txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EBADF, Message: "unknown fid"})
				break
			}
			opPath = f.path
			meta, statErr := s.fs.Stat(f.path)
			if statErr != nil {
				txBytes, writeErr = sendErr(tag, isLegacy, statErr)
				break
			}
			txBytes, writeErr = sendReply(MsgRgetattr, tag, encodeRgetattr(metaToGetattr(meta)))

		default:
			opName = "Tunknown"
			txBytes, writeErr = sendErr(tag, isLegacy, &WireError{Errno: EOPNOTSUPP, Message: "unsupported 9P operation"})
		}

		if s.observer != nil && opName != "" {
			s.observer(opName, opPath, time.Since(opStart), rxBytes+txBytes)
		}
		if writeErr != nil {
			return
		}
	}
}

// MemoryTree is an in-memory thread-safe implementation of FS for tests and PBT.
type MemoryTree struct {
	mu    sync.RWMutex
	files map[string]*memFile
}

type memFile struct {
	data     []byte
	writable bool
	version  uint32
	mtime    time.Time
}

// NewMemoryTree creates a synthetic in-memory filesystem tree.
func NewMemoryTree() *MemoryTree {
	return &MemoryTree{
		files: make(map[string]*memFile),
	}
}

// SetFile inserts or updates a file at p.
func (m *MemoryTree) SetFile(p string, data []byte, writable bool) {
	cp := CleanPath(p)
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.files[cp]
	ver := uint32(1)
	if ok {
		ver = prev.version + 1
	}
	copied := make([]byte, len(data))
	copy(copied, data)
	m.files[cp] = &memFile{
		data:     copied,
		writable: writable,
		version:  ver,
		mtime:    time.Now(),
	}
}

func (m *MemoryTree) isDirLocked(cp string) bool {
	if cp == "/" {
		return true
	}
	prefix := cp + "/"
	for k := range m.files {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// Stat returns NodeMeta for p.
func (m *MemoryTree) Stat(p string) (NodeMeta, error) {
	cp := CleanPath(p)
	m.mu.RLock()
	defer m.mu.RUnlock()

	if f, ok := m.files[cp]; ok {
		return NodeMeta{
			Path:     cp,
			Name:     path.Base(cp),
			IsDir:    false,
			Writable: f.writable,
			Mode:     0o444,
			Qid:      Qid{Type: QTFILE, Version: f.version, Path: QidPath(cp)},
			Size:     uint64(len(f.data)),
			Mtime:    f.mtime,
		}, nil
	}
	if m.isDirLocked(cp) {
		name := path.Base(cp)
		if cp == "/" {
			name = "/"
		}
		return NodeMeta{
			Path:  cp,
			Name:  name,
			IsDir: true,
			Mode:  DMDIR | 0o555,
			Qid:   Qid{Type: QTDIR, Version: 1, Path: QidPath(cp)},
			Mtime: time.Now(),
		}, nil
	}
	return NodeMeta{}, ErrNotFound
}

// List returns sorted immediate children of directory p.
func (m *MemoryTree) List(p string) ([]NodeMeta, error) {
	cp := CleanPath(p)
	m.mu.RLock()
	defer m.mu.RUnlock()

	if _, ok := m.files[cp]; ok {
		return nil, ErrNotDir
	}
	if !m.isDirLocked(cp) {
		return nil, ErrNotFound
	}

	prefix := "/"
	if cp != "/" {
		prefix = cp + "/"
	}
	seen := make(map[string]NodeMeta)
	for k, f := range m.files {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		if rest == "" {
			continue
		}
		idx := strings.IndexByte(rest, '/')
		if idx == -1 {
			seen[rest] = NodeMeta{
				Path:     k,
				Name:     rest,
				IsDir:    false,
				Writable: f.writable,
				Mode:     0o444,
				Qid:      Qid{Type: QTFILE, Version: f.version, Path: QidPath(k)},
				Size:     uint64(len(f.data)),
				Mtime:    f.mtime,
			}
		} else {
			dirName := rest[:idx]
			if _, exists := seen[dirName]; !exists {
				dirPath := prefix + dirName
				seen[dirName] = NodeMeta{
					Path:  dirPath,
					Name:  dirName,
					IsDir: true,
					Mode:  DMDIR | 0o555,
					Qid:   Qid{Type: QTDIR, Version: 1, Path: QidPath(dirPath)},
					Mtime: time.Now(),
				}
			}
		}
	}

	out := make([]NodeMeta, 0, len(seen))
	for _, meta := range seen {
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Read returns a copy of file bytes at p.
func (m *MemoryTree) Read(p string) ([]byte, error) {
	cp := CleanPath(p)
	m.mu.RLock()
	defer m.mu.RUnlock()

	if f, ok := m.files[cp]; ok {
		out := make([]byte, len(f.data))
		copy(out, f.data)
		return out, nil
	}
	if m.isDirLocked(cp) {
		return nil, ErrIsDir
	}
	return nil, ErrNotFound
}

// Write updates writable files at p.
func (m *MemoryTree) Write(p string, data []byte) (int, error) {
	cp := CleanPath(p)
	m.mu.Lock()
	defer m.mu.Unlock()

	if f, ok := m.files[cp]; ok {
		if !f.writable {
			return 0, ErrReadOnly
		}
		f.data = make([]byte, len(data))
		copy(f.data, data)
		f.version++
		f.mtime = time.Now()
		return len(data), nil
	}
	if m.isDirLocked(cp) {
		return 0, ErrIsDir
	}
	return 0, ErrNotFound
}
