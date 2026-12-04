package mockairfs

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestFUSEMountRoundTrip(t *testing.T) {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("/dev/fuse not available")
	}
	hostDir := t.TempDir()
	mnt := t.TempDir()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	s := &Server{Dir: hostDir, Addr: addr}
	go func() { _ = s.ListenAndServe() }()

	cli := NewClient(addr)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := cli.List(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not come up")
		}
		time.Sleep(20 * time.Millisecond)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- Mount(MountOptions{Addr: addr, MountPoint: mnt, AllowOther: false})
	}()
	t.Cleanup(func() {
		_ = unmountFUSE(mnt)
		time.Sleep(50 * time.Millisecond)
	})
	// Wait until the path is a real FUSE mount, not the underlying temp dir.
	ready := time.Now().Add(5 * time.Second)
	for !isFUSE(mnt) {
		select {
		case err := <-errCh:
			t.Fatalf("mount failed: %v", err)
		default:
		}
		if time.Now().After(ready) {
			t.Fatal("mount did not come up")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := os.WriteFile(filepath.Join(mnt, "alice"), []byte("from-mount"), 0o666); err != nil {
		t.Fatalf("write via mount: %v", err)
	}
	host, err := os.ReadFile(filepath.Join(hostDir, "alice"))
	if err != nil || string(host) != "from-mount" {
		t.Fatalf("host should see mount write: %q %v", host, err)
	}
	// Other peer file written on the host must appear in the mount.
	if err := os.WriteFile(filepath.Join(hostDir, "bob"), []byte("from-host"), 0o666); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for i := 0; i < 40; i++ {
		got, err = os.ReadFile(filepath.Join(mnt, "bob"))
		if err == nil && string(got) == "from-host" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if string(got) != "from-host" {
		t.Fatalf("mount should see host write: %q %v", got, err)
	}
	if err := os.Remove(filepath.Join(mnt, "alice")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(hostDir, "alice")); !os.IsNotExist(err) {
		t.Fatalf("host alice still present: %v", err)
	}
	if err := unmountFUSE(mnt); err != nil {
		t.Logf("unmount: %v", err)
	}
}

func unmountFUSE(path string) error {
	if err := exec.Command("fusermount3", "-u", path).Run(); err == nil {
		return nil
	}
	if err := exec.Command("fusermount", "-u", path).Run(); err == nil {
		return nil
	}
	return syscall.Unmount(path, syscall.MNT_DETACH)
}

func isFUSE(path string) bool {
	const fuseSuperMagic = 0x65735546
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false
	}
	return st.Type == fuseSuperMagic
}
