//go:build !linux

package ppu

import "errors"

// ErrUnsupported is returned by the hardware layer on non-Linux hosts. The
// operator and the agent only run on Linux; these stubs exist so that
// `go test ./...` and IDE tooling work on developer workstations.

var ErrUnsupported = errors.New("ppu: device discovery is only supported on linux")

type DevNode struct {
	Path   string
	Suffix int
	Major  uint32
	Minor  uint32
	Rdev   uint64
}

func ScanDevNodes(devRoot string) ([]DevNode, error) { return nil, ErrUnsupported }

func MakeRdev(major, minor uint32) uint64 {
	return uint64(major&0xfff)<<8 |
		uint64(minor&0xff) |
		uint64(minor)&^uint64(0xff)<<12 |
		uint64(major)&^uint64(0xfff)<<32
}

func sharedControlNodesPresent(devRoot string) (bool, []string) { return false, nil }
