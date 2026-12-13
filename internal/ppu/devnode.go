//go:build linux

package ppu

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// DevNode is one /dev/alixpu_ppu<N> character device with its verified rdev.
type DevNode struct {
	Path   string
	Suffix int
	Major  uint32
	Minor  uint32
	Rdev   uint64
}

// ScanDevNodes enumerates /dev/alixpu_ppu* and records the real device numbers
// via stat(2).
//
// The suffix N is NOT assumed to equal the driver's device minor. Vendors and
// SDK versions differ (GPUStack saw minor-1, GPUWorks saw vfio renumbering), and
// a wrong mapping means a container is handed someone else's card. Only rdev
// equality is trusted, which is why this function returns Major/Minor and not
// just the path.
func ScanDevNodes(devRoot string) ([]DevNode, error) {
	matches, err := filepath.Glob(filepath.Join(devRoot, CardNodePattern))
	if err != nil {
		return nil, err
	}

	out := make([]DevNode, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		suffixStr := strings.TrimPrefix(base, "alixpu_ppu")
		suffix, err := strconv.Atoi(suffixStr)
		if err != nil {
			// Not a card node (e.g. alixpu_ppu_caps). Skip silently.
			continue
		}

		fi, err := os.Stat(m)
		if err != nil {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		rdev := uint64(st.Rdev)

		out = append(out, DevNode{
			Path:   m,
			Suffix: suffix,
			Major:  devMajor(rdev),
			Minor:  devMinor(rdev),
			Rdev:   rdev,
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Suffix < out[j].Suffix })
	return out, nil
}

// MakeRdev builds a Linux dev_t from major/minor the same way glibc's
// gnu_dev_makedev does. Kept local so this package needs no extra dependency.
func MakeRdev(major, minor uint32) uint64 {
	return uint64(major&0xfff)<<8 |
		uint64(minor&0xff) |
		uint64(minor)&^uint64(0xff)<<12 |
		uint64(major)&^uint64(0xfff)<<32
}

func devMajor(rdev uint64) uint32 {
	return uint32((rdev>>8)&0xfff) | uint32((rdev>>32)&^uint64(0xfff))
}

func devMinor(rdev uint64) uint32 {
	return uint32(rdev&0xff) | uint32((rdev>>12)&^uint64(0xff))
}

// sharedControlNodesPresent checks that /dev/alixpu and /dev/alixpu_ctl exist.
//
// Both are required: without alixpu the application cannot allocate memory or
// create queues, and without alixpu_ctl ppu-smi cannot debug the container.
// A missing one means "do not report cards on this node at all" — reporting a
// card that can be scheduled but not used is worse than reporting nothing.
func sharedControlNodesPresent(devRoot string) (bool, []string) {
	missing := make([]string, 0, 2)
	for _, name := range []string{NodeBase, NodeCtl} {
		if _, err := os.Stat(filepath.Join(devRoot, name)); err != nil {
			missing = append(missing, name)
		}
	}
	return len(missing) == 0, missing
}
