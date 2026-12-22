// SPDX-License-Identifier: AGPL-3.0-or-later

package labels

import (
	"bytes"
	"fmt"
	"io"
)

// labelsPerSheet is the number of labels on one Avery L4731REV sheet.
const labelsPerSheet = 189

// Sheet writes the PDF of 189 labels from start up.
func Sheet(w io.Writer, start int) error {
	if start < 1 || start+labelsPerSheet-1 > 99999 {
		return fmt.Errorf("sheet start %d does not fit five digit numbers", start)
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	// Objects are written in order; offsets are kept for the xref table.
	offsets := make([]int, 0, 6)
	obj := func(body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595.2756 841.8898] /Resources << /Font << /F1 5 0 R /F2 6 0 R >> >> /Contents 4 0 R >>")
	content := sheetContent(start)
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold >>")

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(offsets)+1)
	buf.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	_, err := w.Write(buf.Bytes())
	return err
}

// dotScale is the diameter of a dot in modules. On an inkjet print the ink
// runs and the dots grow: on paper, dots of this size kept the most of the
// designs that were tried. Drawn on a screen they stand too far apart for a
// reader, which is no reason to make them larger.
const dotScale = 0.8

// page geometry in millimetres, from the Avery L4731REV definition on A4.
const (
	pageWidthMM   = 210.0
	pageHeightMM  = 297.0
	labelLeftMM   = (605 - 115) * 25.4 / 1440
	labelTopMM    = 765 * 25.4 / 1440
	acrossMM      = 1583 * 25.4 / 1440
	downMM        = 566 * 25.4 / 1440
	labelWidthMM  = 1440 * 25.4 / 1440
	labelHeightMM = 566 * 25.4 / 1440
	codeInsetMM   = 1.3
	codeModuleMM  = 0.50
	textGapMM     = 1.3
	asnBaselineMM = 4.5
	numBaselineMM = 7.8
	cols          = 7
	rows          = 27
)

func pt(mm float64) float64 { return mm * 72 / 25.4 }

// sheetContent builds the page drawing commands: one Data Matrix and two
// pieces of text for every label, position by position from the top left.
func sheetContent(start int) []byte {
	var b bytes.Buffer
	pageH := pt(pageHeightMM)
	for i := 0; i < labelsPerSheet; i++ {
		col := i % cols
		row := i / cols
		left := labelLeftMM + float64(col)*acrossMM
		top := labelTopMM + float64(row)*downMM
		text := fmt.Sprintf("ASN%05d", start+i)
		m, err := Matrix(text)
		if err != nil {
			// start and the five digits are checked by Sheet, so this cannot happen.
			panic(err)
		}
		module := codeModuleMM
		codeTop := top + (labelHeightMM-float64(len(m))*module)/2
		radius := module * dotScale / 2
		k := 0.5522847498 * radius
		for y, line := range m {
			for x, black := range line {
				if !black {
					continue
				}
				cx := left + codeInsetMM + (float64(x)+0.5)*module
				cy := codeTop + (float64(y)+0.5)*module
				px, py := pt(cx), pageH-pt(cy)
				r := pt(radius)
				ck := pt(k)
				fmt.Fprintf(&b, "%.3f %.3f m %.3f %.3f %.3f %.3f %.3f %.3f c %.3f %.3f %.3f %.3f %.3f %.3f c %.3f %.3f %.3f %.3f %.3f %.3f c %.3f %.3f %.3f %.3f %.3f %.3f c f\n",
					px, py+r,
					px+ck, py+r, px+r, py+ck, px+r, py,
					px+r, py-ck, px+ck, py-r, px, py-r,
					px-ck, py-r, px-r, py-ck, px-r, py,
					px-r, py+ck, px-ck, py+r, px, py+r)
			}
		}
		textX := pt(left + codeInsetMM + float64(len(m))*module + textGapMM)
		asnY := pageH - pt(top+asnBaselineMM)
		numY := pageH - pt(top+numBaselineMM)
		fmt.Fprintf(&b, "BT /F2 8 Tf %.3f %.3f Td (ASN) Tj ET\n", textX, asnY)
		fmt.Fprintf(&b, "BT /F1 8 Tf %.3f %.3f Td (%05d) Tj ET\n", textX, numY, start+i)
	}
	return b.Bytes()
}
