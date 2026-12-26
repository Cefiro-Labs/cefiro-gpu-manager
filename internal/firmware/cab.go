package firmware

import (
	"bytes"
	"encoding/binary"

	"cefiro-gpu-manager/internal/i18n"
)

var errCab = i18n.Err(
	"El archivo .cab está dañado o incompleto. Descárgalo otra vez.",
	"The .cab file is damaged or incomplete. Download it again.")

// readCab lists the files of a cabinet. Only uncompressed ones are read, which is
// how LVFS publishes these.
func readCab(b []byte) (files []file, err error) {
	// Every offset comes from the file: a read out of range ends here.
	defer func() {
		if recover() != nil {
			files, err = nil, errCab
		}
	}()
	le := binary.LittleEndian
	if len(b) < 36 || string(b[:4]) != "MSCF" || int(le.Uint32(b[8:])) > len(b) {
		return nil, errCab
	}
	offset, folders, count, flags := int(le.Uint32(b[16:])), int(le.Uint16(b[26:])), int(le.Uint16(b[28:])), le.Uint16(b[30:])
	if flags&3 != 0 {
		return nil, i18n.Err("Este .cab es solo una parte de un conjunto.", "This .cab is only one part of a set.")
	}
	p, perFolder, perBlock := 36, 0, 0
	if flags&4 != 0 { // space reserved for signatures
		perFolder, perBlock = int(b[38]), int(b[39])
		p += 4 + int(le.Uint16(b[36:]))
	}
	// Nothing is compressed, so what comes out cannot be larger than the file:
	// more means entries that share data to exhaust the memory or CPU.
	if p > len(b) || folders > len(b)/8 || folders > (len(b)-p)/(8+perFolder) || offset > len(b) || count > len(b)/16 {
		return nil, errCab
	}
	stored, listed, totalBlocks := 0, 0, 0
	contents := make([][]byte, folders)
	for i := range contents {
		at, blocks, method := int(le.Uint32(b[p:])), int(le.Uint16(b[p+4:])), le.Uint16(b[p+6:])
		p += 8 + perFolder
		if method&15 != 0 {
			return nil, i18n.Err(
				"Este .cab está comprimido y Cefiro solo lee los de LVFS, que no lo están. Descomprímelo y sube los .bin.",
				"This .cab is compressed and Cefiro only reads the ones from LVFS, which are not. Unpack it and upload the .bin files.")
		}
		if totalBlocks += blocks; totalBlocks > len(b)/8 {
			return nil, errCab
		}
		var data bytes.Buffer
		for range blocks {
			sum, size, uncomp := le.Uint32(b[at:]), int(le.Uint16(b[at+4:])), int(le.Uint16(b[at+6:]))
			if uncomp != size {
				return nil, errCab
			}
			from := at + 8 + perBlock
			if sum != 0 && sum != cabSum(b[at+4:at+8], cabSum(b[from:from+size], 0)) {
				return nil, errCab
			}
			if stored += size; stored > len(b) {
				return nil, errCab
			}
			data.Write(b[from : from+size])
			at = from + size
		}
		contents[i] = data.Bytes()
	}
	for range count {
		size, start, folder := int(le.Uint32(b[offset:])), int(le.Uint32(b[offset+4:])), int(le.Uint16(b[offset+8:]))
		if listed += size; listed > len(b) || folder >= len(contents) || start > len(contents[folder])-size {
			return nil, errCab
		}
		offset += 16
		nul := bytes.IndexByte(b[offset:], 0)
		if nul < 0 {
			return nil, errCab
		}
		end := offset + nul
		files = append(files, file{cleanName(string(b[offset:end])), contents[folder][start : start+size]})
		offset = end + 1
	}
	return files, nil
}

// cabSum is the checksum of a cabinet's blocks: an exclusive or of 32-bit words,
// with the odd bytes at the end taken in reverse order.
func cabSum(b []byte, sum uint32) uint32 {
	for ; len(b) >= 4; b = b[4:] {
		sum ^= binary.LittleEndian.Uint32(b)
	}
	var last uint32
	for _, c := range b {
		last = last<<8 | uint32(c)
	}
	return sum ^ last
}
