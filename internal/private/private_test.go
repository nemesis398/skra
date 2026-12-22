// SPDX-License-Identifier: AGPL-3.0-or-later

package private

import (
	"reflect"
	"testing"
)

// taxID puts the check digit after ten digits.
func taxID(ten string) string {
	for c := '0'; c <= '9'; c++ {
		product := 10
		for _, r := range ten {
			if product = (product + int(r-'0')) % 10; product == 0 {
				product = 10
			}
			product = product * 2 % 11
		}
		if (product+int(c-'0'))%10 == 1 {
			return ten + string(c)
		}
	}
	return ""
}

func TestFindNumbers(t *testing.T) {
	tests := []struct {
		name  string
		words []string
		want  []Match
	}{
		{
			name:  "IBAN in one word",
			words: []string{"IBAN:", "DE89370400440532013000"},
			want:  []Match{{Kind: "IBAN", Words: []int{1}}},
		},
		{
			name:  "IBAN split over words",
			words: []string{"IBAN", "DE89", "3704", "0044", "0532", "0130", "00"},
			want:  []Match{{Kind: "IBAN", Words: []int{1, 2, 3, 4, 5, 6}}},
		},
		{
			name:  "IBAN with spaces inside words",
			words: []string{"DE89 3704", "0044 0532", "0130 00"},
			want:  []Match{{Kind: "IBAN", Words: []int{0, 1, 2}}},
		},
		{
			name:  "IBAN in lowercase",
			words: []string{"de89370400440532013000"},
			want:  []Match{{Kind: "IBAN", Words: []int{0}}},
		},
		{
			name:  "IBAN with the check digits changed",
			words: []string{"DE88370400440532013000"},
		},
		{
			name:  "IBAN with one digit changed",
			words: []string{"DE89370400440532013001"},
		},
		{
			name:  "IBAN with another digit changed",
			words: []string{"DE89370400440532013010"},
		},
		{
			name:  "tax ID in one word",
			words: []string{"86095742719"},
			want:  []Match{{Kind: "tax ID", Words: []int{0}}},
		},
		{
			name:  "tax ID split over words",
			words: []string{"Steuer-ID:", "86", "095", "742", "719"},
			want:  []Match{{Kind: "tax ID", Words: []int{1, 2, 3, 4}}},
		},
		{
			name:  "tax ID with the check digit changed",
			words: []string{"86095742718"},
		},
		{
			name:  "tax ID with another digit changed",
			words: []string{"86195742719"},
		},
		{
			name:  "tax ID with all digits different",
			words: []string{"12345678903"},
		},
		{
			name:  "tax ID with a digit three times in a row",
			words: []string{taxID("1112345678")},
		},
		{
			name:  "tax ID with a digit three times",
			words: []string{taxID("1213456178")},
			want:  []Match{{Kind: "tax ID", Words: []int{0}}},
		},
		{
			name:  "tax ID with two digits twice",
			words: []string{taxID("1123344567")},
		},
		{
			name:  "health insurance number with a letter past I",
			words: []string{"T032456893"},
			want:  []Match{{Kind: "health insurance number", Words: []int{0}}},
		},
		{
			name:  "health insurance number in one word",
			words: []string{"A123456780"},
			want:  []Match{{Kind: "health insurance number", Words: []int{0}}},
		},
		{
			name:  "health insurance number split over words",
			words: []string{"A123", "456", "780"},
			want:  []Match{{Kind: "health insurance number", Words: []int{0, 1, 2}}},
		},
		{
			name:  "health insurance number with spaces inside one word",
			words: []string{"A123 456 780"},
			want:  []Match{{Kind: "health insurance number", Words: []int{0}}},
		},
		{
			name:  "health insurance number with the check digit changed",
			words: []string{"A123456781"},
		},
		{
			name:  "health insurance number with another digit changed",
			words: []string{"A123456791"},
		},
		{
			name:  "invoice number",
			words: []string{"RE-2026-00123456"},
		},
		{
			name:  "long invoice number",
			words: []string{"202600123456"},
		},
		{
			name:  "phone number",
			words: []string{"+49 30 12345678"},
		},
		{
			name:  "phone number with a leading zero",
			words: []string{"030 12345678"},
		},
		{
			name:  "number inside a longer token",
			words: []string{"XDE89370400440532013000"},
		},
		{
			name:  "IBAN with one digit too many",
			words: []string{"DE893704004405320130001"},
		},
		{
			name:  "tax ID with one digit too many",
			words: []string{"860957427190"},
		},
		{
			name:  "health insurance number with one digit too many",
			words: []string{"A1234567800"},
		},
		{
			name:  "a number does not cross a line",
			words: []string{"DE89\n3704 0044 0532 0130 00"},
		},
		{
			name:  "an empty word ends the line",
			words: []string{"DE89", "", "3704 0044 0532 0130 00"},
		},
		{
			name: "several numbers in page order",
			words: []string{
				"IBAN", "DE89", "3704", "0044", "0532", "0130", "00",
				"Steuer-ID:", "86", "095", "742", "719",
				"Versichertennummer", "A123", "456", "780",
			},
			want: []Match{
				{Kind: "IBAN", Words: []int{1, 2, 3, 4, 5, 6}},
				{Kind: "tax ID", Words: []int{8, 9, 10, 11}},
				{Kind: "health insurance number", Words: []int{13, 14, 15}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Find(tc.words)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Find(%q) = %+v, want %+v", tc.words, got, tc.want)
			}
		})
	}
}
