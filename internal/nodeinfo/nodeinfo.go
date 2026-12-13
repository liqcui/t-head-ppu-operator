// Package nodeinfo turns PPU facts into the small set of judgements used for
// node classification.
//
// Kept separate from labeler because two different callers need it: the labeler
// (to write labels) and the validator (to decide whether a node is expected to
// have cards at all). Duplicating the board-type mapping in both would drift.
package nodeinfo

import (
	"strings"

	"github.com/liqcui/t-head-gpu-operator/internal/ppu"
)

// BoardFacts is the product identity derived from the board-type label that the
// provisioning image (or the official scheduler action) writes.
type BoardFacts struct {
	Product string
	Family  string
}

// boardTypes maps the values used by t-head/ppu-scheduler-action to the product
// and family labels. Unknown values are passed through as the product with an
// empty family, which is still better than dropping the information.
var boardTypes = map[string]BoardFacts{
	"ZW-M890P": {Product: "M890P", Family: "gpgpu2"},
	"ZW-M890":  {Product: "M890", Family: "gpgpu2"},
	"OAM-810E": {Product: "810E", Family: "ppu001"},
	"OAM-810":  {Product: "810", Family: "ppu001"},
	"ZW-M530":  {Product: "M530", Family: "gpgpu2"},
}

// FromBoardType normalises a board-type label. Case and whitespace are ignored
// because the label is written by several different provisioning paths.
func FromBoardType(boardType string) BoardFacts {
	key := strings.ToUpper(strings.TrimSpace(boardType))
	if f, ok := boardTypes[key]; ok {
		return f
	}
	if key == "" {
		return BoardFacts{}
	}
	return BoardFacts{Product: key}
}

// DeviceCount is the number of allocatable cards.
func DeviceCount(inv *ppu.Inventory) int { return len(inv.Allocatable()) }

// HasHardware reports whether the node has any PPU PCI function, regardless of
// whether the driver exposes it. Used to distinguish "no card installed" from
// "card installed but broken" — a distinction the labeler cannot express with
// gpu.installed alone, hence the gpu.ready label.
func HasHardware(inv *ppu.Inventory) bool { return len(inv.PCIDevices) > 0 }

// PPUPresent reports whether this node should run PPU workloads.
func PPUPresent(inv *ppu.Inventory) bool { return len(inv.Allocatable()) > 0 }

// HumanSummary is a one-line description used in logs and events.
func HumanSummary(inv *ppu.Inventory) string {
	models := inv.Models()
	if len(models) == 0 {
		return "no allocatable PPU"
	}
	parts := make([]string, 0, len(models))
	for m, n := range models {
		parts = append(parts, m+"x"+itoa(n))
	}
	return strings.Join(parts, ",")
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
