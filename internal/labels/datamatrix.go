// SPDX-License-Identifier: AGPL-3.0-or-later

// Package labels makes the Data Matrix codes and the PDF sheet of ASN labels.
package labels

import "fmt"

// symbolInfo describes one square ECC 200 size with a single data region.
type symbolInfo struct {
	size    int // rows and columns of the symbol, finder pattern included
	dataCap int // data codewords before error correction
	ecc     int // error correction codewords
	region  int // rows and columns of the data region
}

// The three small square sizes cover the ISO test text and an ASN label.
var symbols = []symbolInfo{
	{size: 10, dataCap: 3, ecc: 5, region: 8},
	{size: 12, dataCap: 5, ecc: 7, region: 10},
	{size: 14, dataCap: 8, ecc: 10, region: 12},
}

// Matrix is the Data Matrix (ECC 200) code of a short text, true for black.
// It is 14 × 14 for "ASN" and five digits.
func Matrix(text string) ([][]bool, error) {
	data, err := encodeASCII(text)
	if err != nil {
		return nil, err
	}
	var sym symbolInfo
	found := false
	for _, s := range symbols {
		if len(data) <= s.dataCap {
			sym = s
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("text %q is too long for the label symbol", text)
	}
	data = pad253(data, sym.dataCap)
	codewords := append(data, ecc(data, sym.ecc)...)
	bits := place(codewords, sym.region)

	out := make([][]bool, sym.size)
	for y := range out {
		out[y] = make([]bool, sym.size)
	}
	for y := 0; y < sym.size; y++ {
		for x := 0; x < sym.size; x++ {
			switch {
			case y == 0:
				out[y][x] = x%2 == 0
			case y == sym.size-1:
				out[y][x] = true
			case x == 0:
				out[y][x] = true
			case x == sym.size-1:
				out[y][x] = y%2 == 1
			default:
				out[y][x] = bits[y-1][x-1]
			}
		}
	}
	return out, nil
}

// encodeASCII turns ASCII text into ECC 200 codewords, pairing consecutive
// digits into one codeword as the standard asks.
func encodeASCII(text string) ([]byte, error) {
	if text == "" {
		return nil, fmt.Errorf("text is empty")
	}
	var out []byte
	for i := 0; i < len(text); {
		c := text[i]
		if c >= '0' && c <= '9' && i+1 < len(text) && text[i+1] >= '0' && text[i+1] <= '9' {
			out = append(out, byte(130+(c-'0')*10+(text[i+1]-'0')))
			i += 2
			continue
		}
		if c < 128 {
			out = append(out, c+1)
		} else {
			out = append(out, 235, c-127)
		}
		i++
	}
	return out, nil
}

// pad253 fills the data codewords to the capacity of the symbol. The first
// pad is 129; the rest are spread by the standard's 253-state algorithm.
func pad253(data []byte, capacity int) []byte {
	if len(data) < capacity {
		data = append(data, 129)
	}
	for len(data) < capacity {
		pos := len(data) + 1 // 1-based codeword position
		pad := 129 + ((149*pos)%253 + 1)
		if pad > 254 {
			pad -= 254
		}
		data = append(data, byte(pad))
	}
	return data
}

// ecc returns the Reed-Solomon error correction codewords over GF(256) with
// primitive polynomial 0x12D and generator roots alpha^1 through alpha^n.
func ecc(data []byte, n int) []byte {
	gen := []byte{1}
	for i := 1; i <= n; i++ {
		root := gfExp[i]
		next := make([]byte, len(gen)+1)
		for j, c := range gen {
			next[j] ^= c
			next[j+1] ^= gfMul(c, root)
		}
		gen = next
	}
	rem := make([]byte, n)
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[n-1] = 0
		if factor != 0 {
			for j := 1; j <= n; j++ {
				rem[j-1] ^= gfMul(gen[j], factor)
			}
		}
	}
	return rem
}

var (
	gfExp [512]byte
	gfLog [256]int
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = i
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x12D
		}
	}
	for i := 255; i < len(gfExp); i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[gfLog[a]+gfLog[b]]
}

// placement holds the data region while the ISO 16022 path fills it.
type placement struct {
	cols, rows int
	codewords  []byte
	bits       []int8 // -1 is not placed yet, 0 is white, 1 is black
}

func place(codewords []byte, size int) [][]bool {
	p := &placement{
		cols:      size,
		rows:      size,
		codewords: codewords,
		bits:      make([]int8, size*size),
	}
	for i := range p.bits {
		p.bits[i] = -1
	}
	p.run()
	out := make([][]bool, size)
	for y := range out {
		out[y] = make([]bool, size)
		for x := 0; x < size; x++ {
			out[y][x] = p.bits[y*size+x] == 1
		}
	}
	return out
}

func (p *placement) has(col, row int) bool {
	return p.bits[row*p.cols+col] >= 0
}

func (p *placement) set(col, row int, v bool) {
	if v {
		p.bits[row*p.cols+col] = 1
	} else {
		p.bits[row*p.cols+col] = 0
	}
}

func (p *placement) module(row, col, pos, bit int) {
	if row < 0 {
		row += p.rows
		col += 4 - ((p.rows + 4) % 8)
	}
	if col < 0 {
		col += p.cols
		row += 4 - ((p.cols + 4) % 8)
	}
	v := p.codewords[pos]&(1<<uint(8-bit)) != 0
	p.set(col, row, v)
}

func (p *placement) utah(row, col, pos int) {
	p.module(row-2, col-2, pos, 1)
	p.module(row-2, col-1, pos, 2)
	p.module(row-1, col-2, pos, 3)
	p.module(row-1, col-1, pos, 4)
	p.module(row-1, col, pos, 5)
	p.module(row, col-2, pos, 6)
	p.module(row, col-1, pos, 7)
	p.module(row, col, pos, 8)
}

func (p *placement) corner1(pos int) {
	p.module(p.rows-1, 0, pos, 1)
	p.module(p.rows-1, 1, pos, 2)
	p.module(p.rows-1, 2, pos, 3)
	p.module(0, p.cols-2, pos, 4)
	p.module(0, p.cols-1, pos, 5)
	p.module(1, p.cols-1, pos, 6)
	p.module(2, p.cols-1, pos, 7)
	p.module(3, p.cols-1, pos, 8)
}

func (p *placement) corner2(pos int) {
	p.module(p.rows-3, 0, pos, 1)
	p.module(p.rows-2, 0, pos, 2)
	p.module(p.rows-1, 0, pos, 3)
	p.module(0, p.cols-4, pos, 4)
	p.module(0, p.cols-3, pos, 5)
	p.module(0, p.cols-2, pos, 6)
	p.module(0, p.cols-1, pos, 7)
	p.module(1, p.cols-1, pos, 8)
}

func (p *placement) corner3(pos int) {
	p.module(p.rows-3, 0, pos, 1)
	p.module(p.rows-2, 0, pos, 2)
	p.module(p.rows-1, 0, pos, 3)
	p.module(0, p.cols-2, pos, 4)
	p.module(0, p.cols-1, pos, 5)
	p.module(1, p.cols-1, pos, 6)
	p.module(2, p.cols-1, pos, 7)
	p.module(3, p.cols-1, pos, 8)
}

func (p *placement) corner4(pos int) {
	p.module(p.rows-1, 0, pos, 1)
	p.module(p.rows-1, p.cols-1, pos, 2)
	p.module(0, p.cols-3, pos, 3)
	p.module(0, p.cols-2, pos, 4)
	p.module(0, p.cols-1, pos, 5)
	p.module(1, p.cols-3, pos, 6)
	p.module(1, p.cols-2, pos, 7)
	p.module(1, p.cols-1, pos, 8)
}

func (p *placement) run() {
	pos := 0
	row := 4
	col := 0
	for {
		if row == p.rows && col == 0 {
			p.corner1(pos)
			pos++
		}
		if row == p.rows-2 && col == 0 && p.cols%4 != 0 {
			p.corner2(pos)
			pos++
		}
		if row == p.rows-2 && col == 0 && p.cols%8 == 4 {
			p.corner3(pos)
			pos++
		}
		if row == p.rows+4 && col == 2 && p.cols%8 == 0 {
			p.corner4(pos)
			pos++
		}
		for {
			if row < p.rows && col >= 0 && !p.has(col, row) {
				p.utah(row, col, pos)
				pos++
			}
			row -= 2
			col += 2
			if row < 0 || col >= p.cols {
				break
			}
		}
		row++
		col += 3
		for {
			if row >= 0 && col < p.cols && !p.has(col, row) {
				p.utah(row, col, pos)
				pos++
			}
			row += 2
			col -= 2
			if row >= p.rows || col < 0 {
				break
			}
		}
		row += 3
		col++
		if row >= p.rows && col >= p.cols {
			break
		}
	}
	if !p.has(p.cols-1, p.rows-1) {
		p.set(p.cols-1, p.rows-1, true)
		p.set(p.cols-2, p.rows-2, true)
	}
}
