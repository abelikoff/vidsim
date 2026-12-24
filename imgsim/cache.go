// ==========================================================================
// vidsim - a tool to compare and group large sets of images for similarity.
//
// Copyright © 2024 Alexander L. Belikoff <alexander@belikoff.net>
//
// This software is released under the BSD 3-Clause License. See the LICENSE
// file for details.
//
// https://github.com/abelikoff/vidsim
//
// ==========================================================================

package imgsim

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
)

const (
	sidecarMagic      = "IMGSIM01"
	sidecarHeaderSize = 48
)

// SidecarPathFor returns the .imgsim cache path for imagePath inside cacheDir.
// When imagePath already resides inside cacheDir (as in vidsim's .vidsim/frameXXXXXX.jpg),
// it returns imagePath + ".imgsim" so compaction can trivially map sidecars back to frames.
func SidecarPathFor(cacheDir, imagePath string) string {
	if cacheDir == "" {
		return ""
	}
	cleanCache := filepath.Clean(cacheDir)
	cleanImg := filepath.Clean(imagePath)
	if filepath.Dir(cleanImg) == cleanCache {
		return cleanImg + ".imgsim"
	}
	absImg, err := filepath.Abs(cleanImg)
	if err != nil {
		absImg = cleanImg
	}
	sum := sha256.Sum256([]byte(absImg))
	return filepath.Join(cleanCache, hex.EncodeToString(sum[:16])+".imgsim")
}

// float32ToFloat16 converts IEEE-754 float32 to IEEE-754 binary16 (round-to-nearest-even).
func float32ToFloat16(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16((b >> 16) & 0x8000)
	exp := int((b>>23)&0xff) - 127 + 15
	mant := b & 0x007fffff

	if exp <= 0 {
		if exp < -10 {
			return sign
		}
		mant |= 0x00800000
		shift := uint(14 - exp)
		halfBit := uint32(1) << (shift - 1)
		odd := (mant >> shift) & 1
		mant = (mant + halfBit - 1 + odd) >> shift
		return sign | uint16(mant)
	}
	if exp >= 31 {
		if exp == 128+15 && mant != 0 {
			return sign | 0x7e00 // quiet NaN
		}
		return sign | 0x7c00 // +/- Inf / clamp overflow
	}
	// Round-to-nearest-even on top 10 mantissa bits (shift right 13)
	odd := (mant >> 13) & 1
	mant += 0x00000fff + odd
	if mant&0x00800000 != 0 {
		mant = 0
		exp++
		if exp >= 31 {
			return sign | 0x7c00
		}
	}
	return sign | uint16(exp<<10) | uint16(mant>>13)
}

var float16LUT [65536]float32

func init() {
	for i := 0; i < 65536; i++ {
		float16LUT[i] = decodeFloat16Slow(uint16(i))
	}
}

func decodeFloat16Slow(h uint16) float32 {
	sign := uint32(h&0x8000) << 16
	exp := uint32(h>>10) & 0x1f
	mant := uint32(h & 0x03ff)

	switch exp {
	case 0:
		if mant == 0 {
			return math.Float32frombits(sign)
		}
		// Subnormal
		e := int32(-14)
		for (mant & 0x0400) == 0 {
			mant <<= 1
			e--
		}
		mant &= 0x03ff
		fExp := uint32(e+127) << 23
		return math.Float32frombits(sign | fExp | (mant << 13))
	case 31:
		if mant == 0 {
			return math.Float32frombits(sign | 0x7f800000)
		}
		return math.Float32frombits(sign | 0x7fc00000 | (mant << 13))
	default:
		fExp := (exp - 15 + 127) << 23
		return math.Float32frombits(sign | fExp | (mant << 13))
	}
}

func writeDescriptorSidecar(sidecarPath string, srcInfo os.FileInfo, d *Descriptor, full *fullResPlanes) error {
	if sidecarPath == "" || full == nil {
		return nil
	}
	n := d.W * d.H
	nh := d.HW * d.HH
	payloadBytes := (nh*3+nh)*4 + (n*6+n*4)*2
	buf := make([]byte, sidecarHeaderSize+payloadBytes)

	copy(buf[0:8], sidecarMagic)
	binary.LittleEndian.PutUint64(buf[8:16], uint64(srcInfo.Size()))
	binary.LittleEndian.PutUint64(buf[16:24], uint64(srcInfo.ModTime().UnixNano()))
	binary.LittleEndian.PutUint32(buf[24:28], uint32(d.W))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(d.H))
	binary.LittleEndian.PutUint32(buf[32:36], uint32(d.HW))
	binary.LittleEndian.PutUint32(buf[36:40], uint32(d.HH))
	if d.IsBlank {
		buf[40] = 1
	}

	off := sidecarHeaderSize
	for _, v := range d.Half3Ch {
		binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(v))
		off += 4
	}
	for _, v := range d.HalfCorners {
		binary.LittleEndian.PutUint32(buf[off:off+4], math.Float32bits(v))
		off += 4
	}
	for _, v := range full.align6 {
		binary.LittleEndian.PutUint16(buf[off:off+2], float32ToFloat16(v))
		off += 2
	}
	for _, v := range full.sgrad4 {
		binary.LittleEndian.PutUint16(buf[off:off+2], float32ToFloat16(v))
		off += 2
	}

	checksum := crc32.ChecksumIEEE(buf[sidecarHeaderSize:])
	binary.LittleEndian.PutUint32(buf[44:48], checksum)

	tmpFile, err := os.CreateTemp(filepath.Dir(sidecarPath), ".imgsim-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	if _, err := tmpFile.Write(buf); err != nil {
		tmpFile.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, sidecarPath); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func readDescriptorSidecar(sidecarPath, imagePath string, srcInfo os.FileInfo, wantFull bool) (*Descriptor, *fullResPlanes, error) {
	buf, err := os.ReadFile(sidecarPath)
	if err != nil {
		return nil, nil, err
	}
	if len(buf) < sidecarHeaderSize || string(buf[0:8]) != sidecarMagic {
		return nil, nil, errors.New("invalid sidecar header")
	}
	savedSize := int64(binary.LittleEndian.Uint64(buf[8:16]))
	savedMtime := int64(binary.LittleEndian.Uint64(buf[16:24]))
	if srcInfo != nil && (srcInfo.Size() != savedSize || srcInfo.ModTime().UnixNano() != savedMtime) {
		return nil, nil, errors.New("stale sidecar")
	}

	w := int(binary.LittleEndian.Uint32(buf[24:28]))
	h := int(binary.LittleEndian.Uint32(buf[28:32]))
	hw := int(binary.LittleEndian.Uint32(buf[32:36]))
	hh := int(binary.LittleEndian.Uint32(buf[36:40]))
	isBlank := buf[40] != 0
	savedCRC := binary.LittleEndian.Uint32(buf[44:48])

	if w < 64 || h < 64 || hw < 32 || hh < 32 || w > 4096 || h > 4096 {
		return nil, nil, fmt.Errorf("invalid sidecar dimensions %dx%d", w, h)
	}
	n := w * h
	nh := hw * hh
	expectedLen := sidecarHeaderSize + (nh*3+nh)*4 + (n*6+n*4)*2
	if len(buf) != expectedLen {
		return nil, nil, errors.New("truncated sidecar")
	}
	if crc32.ChecksumIEEE(buf[sidecarHeaderSize:]) != savedCRC {
		return nil, nil, errors.New("corrupt sidecar CRC")
	}

	off := sidecarHeaderSize
	half3Ch := make([]float32, nh*3)
	for i := range half3Ch {
		half3Ch[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[off : off+4]))
		off += 4
	}
	halfCorners := make([]float32, nh)
	for i := range halfCorners {
		halfCorners[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[off : off+4]))
		off += 4
	}

	var full *fullResPlanes
	if wantFull {
		full = decodeFullPlanesFromSidecarPayload(buf[off:], n)
	}

	desc := &Descriptor{
		id:          nextDescID(),
		Path:        imagePath,
		W:           w,
		H:           h,
		HW:          hw,
		HH:          hh,
		Half3Ch:     half3Ch,
		HalfCorners: halfCorners,
		IsBlank:     isBlank,
		blockGrid:   getBlockGrid(w, h),
		sidecarPath: sidecarPath,
	}
	return desc, full, nil
}

func readFullPlanesOnlyFromSidecar(sidecarPath string, w, h, hw, hh int) (*fullResPlanes, error) {
	buf, err := os.ReadFile(sidecarPath)
	if err != nil {
		return nil, err
	}
	n := w * h
	nh := hw * hh
	fullOff := sidecarHeaderSize + (nh*3+nh)*4
	expectedLen := fullOff + (n*6+n*4)*2
	if len(buf) != expectedLen || string(buf[0:8]) != sidecarMagic {
		return nil, errors.New("invalid sidecar")
	}
	return decodeFullPlanesFromSidecarPayload(buf[fullOff:], n), nil
}

func decodeFullPlanesFromSidecarPayload(payload []byte, n int) *fullResPlanes {
	align6 := make([]float32, n*6)
	sgrad4 := make([]float32, n*4)
	off := 0
	for i := range align6 {
		align6[i] = float16LUT[binary.LittleEndian.Uint16(payload[off:off+2])]
		off += 2
	}
	for i := range sgrad4 {
		sgrad4[i] = float16LUT[binary.LittleEndian.Uint16(payload[off:off+2])]
		off += 2
	}
	return &fullResPlanes{align6: align6, sgrad4: sgrad4}
}
