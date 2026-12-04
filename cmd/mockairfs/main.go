// Command mockairfs mounts a host directory into Android emulators so two
// apps can exchange 255-byte mock-radio frames through ordinary files.
//
// The official emulator QEMU builds virtio-9p but the guest kernel does not
// (it has virtiofs instead, which this QEMU does not expose). This tool
// therefore serves the host folder over HTTP and FUSE-mounts it as root
// on each emulator at /data/local/tmp/wifichat-air.
//
//	mockairfs serve  -dir /workspace/wifichat-mock-air -listen 0.0.0.0:17832
//	mockairfs mount  -addr 127.0.0.1:17832 /data/local/tmp/wifichat-air
package main

import (
	"flag"
	"fmt"
	"os"

	"wifichat/pkg/mockairfs"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		dir := fs.String("dir", mockairfs.DefaultHostDir, "host directory to share")
		listen := fs.String("listen", mockairfs.DefaultAddr, "listen address")
		_ = fs.Parse(os.Args[2:])
		s := &mockairfs.Server{Dir: *dir, Addr: *listen}
		fmt.Fprintf(os.Stderr, "mockairfs serve dir=%s listen=%s\n", *dir, *listen)
		if err := s.ListenAndServe(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "mount":
		fs := flag.NewFlagSet("mount", flag.ExitOnError)
		addr := fs.String("addr", mockairfs.DefaultAddr, "folder server host:port")
		allowOther := fs.Bool("allow-other", true, "allow non-root uids (needed for the app)")
		debug := fs.Bool("debug", false, "log FUSE traffic")
		_ = fs.Parse(os.Args[2:])
		point := mockairfs.DefaultGuestDir
		if fs.NArg() >= 1 {
			point = fs.Arg(0)
		}
		fmt.Fprintf(os.Stderr, "mockairfs mount addr=%s at %s\n", *addr, point)
		err := mockairfs.Mount(mockairfs.MountOptions{
			Addr:       *addr,
			MountPoint: point,
			AllowOther: *allowOther,
			Debug:      *debug,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "-h", "-help", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage:
  mockairfs serve [-dir DIR] [-listen ADDR]
  mockairfs mount [-addr HOST:PORT] [-allow-other] [MOUNTPOINT]
`)
}
