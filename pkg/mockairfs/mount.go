package mockairfs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// MountOptions control the guest-side FUSE mount of the shared folder.
type MountOptions struct {
	// Addr is host:port of the folder server (or a full http:// URL).
	Addr string
	// MountPoint is the local directory to mount.
	MountPoint string
	// AllowOther lets the untrusted_app uid read and write the mount
	// (required on Android; the daemon itself runs as root).
	AllowOther bool
	// Debug logs FUSE traffic to stderr.
	Debug bool
}

// Mount attaches the remote shared folder at opts.MountPoint and blocks
// until the mount is torn down. The process should be run as root on the
// emulator so it can open /dev/fuse and mount(2) without fusermount.
func Mount(opts MountOptions) error {
	if opts.Addr == "" {
		opts.Addr = DefaultAddr
	}
	if opts.MountPoint == "" {
		opts.MountPoint = DefaultGuestDir
	}
	if err := os.MkdirAll(opts.MountPoint, 0o777); err != nil {
		return err
	}
	_ = os.Chmod(opts.MountPoint, 0o777)

	cli := NewClient(opts.Addr)
	zero := time.Duration(0)
	root := &rootNode{cli: cli}
	fopts := &fs.Options{
		EntryTimeout:    &zero,
		AttrTimeout:     &zero,
		NegativeTimeout: &zero,
		MountOptions: fuse.MountOptions{
			Name:       "mockairfs",
			FsName:     "wifichat-air",
			AllowOther: opts.AllowOther,
			// Android has no fusermount, so mount(2) /dev/fuse directly.
			// On a developer machine, prefer fusermount if it exists.
			DirectMount:       useDirectMount(),
			DirectMountStrict: false,
			Debug:             opts.Debug,
			DisableXAttrs:     true,
		},
	}
	server, err := fs.Mount(opts.MountPoint, root, fopts)
	if err != nil {
		return err
	}
	server.Wait()
	return nil
}

type rootNode struct {
	fs.Inode
	cli *Client
}

func (r *rootNode) Getattr(ctx context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = fuse.S_IFDIR | 0777
	out.Nlink = 2
	out.Uid = uint32(os.Getuid())
	out.Gid = uint32(os.Getgid())
	return 0
}

func (r *rootNode) Readdir(_ context.Context) (fs.DirStream, syscall.Errno) {
	list, err := r.cli.List()
	if err != nil {
		return nil, syscall.EIO
	}
	entries := make([]fuse.DirEntry, 0, len(list))
	for _, f := range list {
		entries = append(entries, fuse.DirEntry{
			Name: f.Name,
			Mode: fuse.S_IFREG,
		})
	}
	return fs.NewListDirStream(entries), 0
}

func (r *rootNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if !ValidName(name) {
		return nil, syscall.ENOENT
	}
	st, err := r.cli.Stat(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, syscall.ENOENT
		}
		return nil, syscall.EIO
	}
	child := r.NewInode(ctx, &fileNode{cli: r.cli, name: name}, fs.StableAttr{Mode: fuse.S_IFREG})
	fillAttr(&out.Attr, st)
	return child, 0
}

func (r *rootNode) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if !ValidName(name) {
		return nil, nil, 0, syscall.EINVAL
	}
	if err := r.cli.Put(name, nil); err != nil {
		return nil, nil, 0, syscall.EIO
	}
	child := r.NewInode(ctx, &fileNode{cli: r.cli, name: name}, fs.StableAttr{Mode: fuse.S_IFREG})
	fillAttr(&out.Attr, FileInfo{Name: name})
	fh := newHandle(r.cli, name, nil, true)
	return child, fh, fuse.FOPEN_DIRECT_IO, 0
}

func (r *rootNode) Unlink(_ context.Context, name string) syscall.Errno {
	if err := r.cli.Delete(name); err != nil && !os.IsNotExist(err) {
		return syscall.EIO
	}
	return 0
}

func (r *rootNode) Rename(_ context.Context, name string, newParent fs.InodeEmbedder, newName string, _ uint32) syscall.Errno {
	if _, ok := newParent.(*rootNode); !ok {
		return syscall.EXDEV
	}
	if !ValidName(name) || !ValidName(newName) {
		return syscall.EINVAL
	}
	if err := r.cli.Rename(name, newName); err != nil {
		if os.IsNotExist(err) {
			return syscall.ENOENT
		}
		return syscall.EIO
	}
	return 0
}

type fileNode struct {
	fs.Inode
	cli  *Client
	name string
}

func (n *fileNode) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	st, err := n.cli.Stat(n.name)
	if err != nil {
		if os.IsNotExist(err) {
			return syscall.ENOENT
		}
		return syscall.EIO
	}
	fillAttr(&out.Attr, st)
	return 0
}

func (n *fileNode) Setattr(_ context.Context, f fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if sz, ok := in.GetSize(); ok {
		if h, ok2 := f.(*fileHandle); ok2 {
			h.truncate(sz)
		} else {
			data, err := n.cli.Read(n.name)
			if err != nil && !os.IsNotExist(err) {
				return syscall.EIO
			}
			if uint64(len(data)) > sz {
				data = data[:sz]
			} else if uint64(len(data)) < sz {
				pad := make([]byte, sz)
				copy(pad, data)
				data = pad
			}
			if err := n.cli.Put(n.name, data); err != nil {
				return syscall.EIO
			}
		}
	}
	st, err := n.cli.Stat(n.name)
	if err != nil {
		if os.IsNotExist(err) {
			fillAttr(&out.Attr, FileInfo{Name: n.name})
			return 0
		}
		return syscall.EIO
	}
	fillAttr(&out.Attr, st)
	return 0
}

func (n *fileNode) Open(_ context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	var data []byte
	trunc := flags&uint32(syscall.O_TRUNC) != 0
	if !trunc {
		var err error
		data, err = n.cli.Read(n.name)
		if err != nil && !os.IsNotExist(err) {
			return nil, 0, syscall.EIO
		}
	}
	return newHandle(n.cli, n.name, data, trunc), fuse.FOPEN_DIRECT_IO, 0
}

type fileHandle struct {
	cli   *Client
	name  string
	buf   []byte
	dirty bool
}

func newHandle(cli *Client, name string, data []byte, dirty bool) *fileHandle {
	if data == nil {
		data = []byte{}
	}
	return &fileHandle{cli: cli, name: name, buf: append([]byte(nil), data...), dirty: dirty}
}

func (h *fileHandle) truncate(sz uint64) {
	if uint64(len(h.buf)) > sz {
		h.buf = h.buf[:sz]
	} else if uint64(len(h.buf)) < sz {
		pad := make([]byte, sz)
		copy(pad, h.buf)
		h.buf = pad
	}
	h.dirty = true
}

func (h *fileHandle) Read(_ context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if off >= int64(len(h.buf)) {
		return fuse.ReadResultData(nil), 0
	}
	end := int(off) + len(dest)
	if end > len(h.buf) {
		end = len(h.buf)
	}
	return fuse.ReadResultData(h.buf[off:end]), 0
}

func (h *fileHandle) Write(_ context.Context, data []byte, off int64) (written uint32, errno syscall.Errno) {
	end := int(off) + len(data)
	if end > MaxFileSize {
		return 0, syscall.EFBIG
	}
	if end > len(h.buf) {
		pad := make([]byte, end)
		copy(pad, h.buf)
		h.buf = pad
	}
	copy(h.buf[off:], data)
	h.dirty = true
	return uint32(len(data)), 0
}

func (h *fileHandle) Flush(_ context.Context) syscall.Errno { return h.persist() }

func (h *fileHandle) Fsync(_ context.Context, _ uint32) syscall.Errno { return h.persist() }

func (h *fileHandle) Release(_ context.Context) syscall.Errno { return h.persist() }

func (h *fileHandle) persist() syscall.Errno {
	if !h.dirty {
		return 0
	}
	if err := h.cli.Put(h.name, h.buf); err != nil {
		return syscall.EIO
	}
	h.dirty = false
	return 0
}

func fillAttr(out *fuse.Attr, st FileInfo) {
	out.Mode = fuse.S_IFREG | 0666
	out.Size = uint64(st.Size)
	out.Nlink = 1
	out.Uid = uint32(os.Getuid())
	out.Gid = uint32(os.Getgid())
	if st.Mtime > 0 {
		sec := st.Mtime / int64(time.Second)
		nsec := st.Mtime % int64(time.Second)
		if nsec < 0 {
			nsec += int64(time.Second)
			sec--
		}
		out.Mtime = uint64(sec)
		out.Mtimensec = uint32(nsec)
	}
}

func useDirectMount() bool {
	_, err := exec.LookPath("fusermount")
	_, err3 := exec.LookPath("fusermount3")
	return err != nil && err3 != nil
}

// AbsMountPoint resolves a user-supplied mount path.
func AbsMountPoint(p string) (string, error) {
	if p == "" {
		p = DefaultGuestDir
	}
	return filepath.Abs(p)
}
