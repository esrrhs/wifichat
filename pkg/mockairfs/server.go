package mockairfs

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FileInfo is a directory entry in the shared folder.
type FileInfo struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // unix nanoseconds
}

// Server exposes a host directory over a tiny HTTP file protocol so each
// emulator can FUSE-mount the same folder.
type Server struct {
	Dir  string
	Addr string
}

// ListenAndServe starts the folder server and blocks.
func (s *Server) ListenAndServe() error {
	dir, err := filepath.Abs(s.Dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	// World-writable so every guest (and the host) can drop a peer file.
	_ = os.Chmod(dir, 0o777)
	s.Dir = dir
	addr := s.Addr
	if addr == "" {
		addr = DefaultAddr
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.serve)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.Addr = ln.Addr().String()
	return http.Serve(ln, mux)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	name = strings.TrimSpace(name)
	if name != "" && !ValidName(name) {
		http.Error(w, "invalid name", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if name == "" {
			s.list(w, r)
			return
		}
		s.get(w, r, name)
	case http.MethodPut:
		if name == "" {
			http.Error(w, "missing name", http.StatusBadRequest)
			return
		}
		s.put(w, r, name)
	case http.MethodDelete:
		if name == "" {
			http.Error(w, "missing name", http.StatusBadRequest)
			return
		}
		s.del(w, name)
	case "MOVE":
		s.move(w, r, name)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !ValidName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, FileInfo{
			Name:  e.Name(),
			Size:  info.Size(),
			Mtime: info.ModTime().UnixNano(),
		})
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, name string) {
	path := filepath.Join(s.Dir, name)
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	w.Header().Set("X-Mtime-Nano", strconv.FormatInt(st.ModTime().UnixNano(), 10))
	if r.Method == http.MethodHead {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	_, _ = io.Copy(w, f)
}

func (s *Server) put(w http.ResponseWriter, r *http.Request, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxFileSize)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if err := atomicWrite(filepath.Join(s.Dir, name), data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) del(w http.ResponseWriter, name string) {
	err := os.Remove(filepath.Join(s.Dir, name))
	if err != nil && !os.IsNotExist(err) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) move(w http.ResponseWriter, r *http.Request, name string) {
	dst := strings.TrimSpace(r.Header.Get("Destination"))
	dst = strings.TrimPrefix(dst, "/")
	if name == "" || !ValidName(dst) {
		http.Error(w, "invalid rename", http.StatusBadRequest)
		return
	}
	srcPath := filepath.Join(s.Dir, name)
	dstPath := filepath.Join(s.Dir, dst)
	if err := os.Rename(srcPath, dstPath); err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".put-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o666); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = os.Chmod(path, 0o666)
	return nil
}

// Client talks to a Server. Used by the FUSE mount and by tests.
type Client struct {
	Base string
	hc   *http.Client
}

func NewClient(base string) *Client {
	base = strings.TrimRight(base, "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &Client{
		Base: base,
		hc:   &http.Client{Timeout: 3 * time.Second},
	}
}

func (c *Client) List() ([]FileInfo, error) {
	res, err := c.hc.Get(c.Base + "/")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list: %s", res.Status)
	}
	var out []FileInfo
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) Stat(name string) (FileInfo, error) {
	if !ValidName(name) {
		return FileInfo{}, os.ErrInvalid
	}
	res, err := c.hc.Head(c.Base + "/" + name)
	if err != nil {
		return FileInfo{}, err
	}
	res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return FileInfo{}, os.ErrNotExist
	}
	if res.StatusCode != http.StatusOK {
		return FileInfo{}, fmt.Errorf("stat %s: %s", name, res.Status)
	}
	size, _ := strconv.ParseInt(res.Header.Get("Content-Length"), 10, 64)
	mt, _ := strconv.ParseInt(res.Header.Get("X-Mtime-Nano"), 10, 64)
	return FileInfo{Name: name, Size: size, Mtime: mt}, nil
}

func (c *Client) Read(name string) ([]byte, error) {
	if !ValidName(name) {
		return nil, os.ErrInvalid
	}
	res, err := c.hc.Get(c.Base + "/" + name)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, os.ErrNotExist
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read %s: %s", name, res.Status)
	}
	return io.ReadAll(io.LimitReader(res.Body, MaxFileSize+1))
}

func (c *Client) Put(name string, data []byte) error {
	if !ValidName(name) {
		return os.ErrInvalid
	}
	if len(data) > MaxFileSize {
		return fmt.Errorf("file too large")
	}
	req, err := http.NewRequest(http.MethodPut, c.Base+"/"+name, strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("put %s: %s %s", name, res.Status, body)
	}
	return nil
}

func (c *Client) Delete(name string) error {
	if !ValidName(name) {
		return os.ErrInvalid
	}
	req, err := http.NewRequest(http.MethodDelete, c.Base+"/"+name, nil)
	if err != nil {
		return err
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete %s: %s", name, res.Status)
	}
	return nil
}

func (c *Client) Rename(oldName, newName string) error {
	if !ValidName(oldName) || !ValidName(newName) {
		return os.ErrInvalid
	}
	req, err := http.NewRequest("MOVE", c.Base+"/"+oldName, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Destination", newName)
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return os.ErrNotExist
	}
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK {
		return fmt.Errorf("rename %s -> %s: %s", oldName, newName, res.Status)
	}
	return nil
}
