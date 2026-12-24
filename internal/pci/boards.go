package pci

import "strings"

// The chip and its driver are Intel's, but most cards are made by others, with their
// own cooler, outputs, limits and firmware. The subsystem id is what tells them
// apart. This list only serves to name them: it can never be complete, so nothing
// may depend on a board being in it.

// makers by PCI subsystem vendor.
var makers = map[string]string{
	"8086": "Intel", "172f": "Sparkle", "204e": "Sparkle", "1849": "ASRock", "207e": "ONIX / ARKN",
	"6688": "Maxsun", "1ef7": "Gunnir", "13fe": "Advantech", "1043": "ASUS",
}

// boards by "device/subvendor:subdevice": what the maker calls the ones whose model is
// known. Of the rest, which are most, only the maker is.
var boards = map[string]string{
	"e212/1ef7:2522": "LP",

	"e211/1849:6023": "Creator", "e211/1849:6024": "Passive",
	"e211/172f:0300": "Blower", "e211/172f:0302": "Passive", "e211/172f:0306": "IB50GX2",
	"e211/204e:0304": "Dual Passive",
	"e211/13fe:3931": "EAI-3931",
	"e211/207e:a023": "Lumi",
	"e211/6688:806c": "Dual 48G", "e211/6688:806e": "24G", "e211/6688:8071": "Dual 48G (GPU 1)", "e211/6688:8072": "Dual 48G (GPU 2)",

	"e222/1849:6027": "Creator",
	"e223/1849:6025": "Creator",
	"e223/172f:0106": "Passive",
}

// Board names who makes a card and which of its boards it is.
func Board(device, subVendor, subDevice string) (maker, board string) {
	maker = makers[subVendor]
	return maker, strings.TrimSpace(maker + " " + boards[device+"/"+subVendor+":"+subDevice])
}
