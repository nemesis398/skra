// SPDX-License-Identifier: AGPL-3.0-or-later

package title

import (
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func TestSuggest(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		lines []string
		want  string
	}{
		{
			name: "German invoice",
			lines: []string{
				"",
				"Muster GmbH · Hauptstraße 12 · 12345 Musterstadt",
				"",
				"Frau Erika Beispiel",
				"Beispielweg 3",
				"",
				"12345 Musterstadt",
				"",
				"Datum: 14.11.2026",
				"",
				"Betreff: Ihre Rechnung",
				"Rechnung Nr. 2026-4711",
			},
			want: "2026-11-14 Muster GmbH Ihre Rechnung",
		},
		{
			name: "English invoice",
			lines: []string{
				"Beispiel Inc. | 100 Main Street | Springfield",
				"",
				"November 14, 2026",
				"",
				"Subject: Invoice 1042",
				"Invoice",
			},
			want: "2026-11-14 Beispiel Inc. Invoice 1042",
		},
		{
			name: "German authority with long month",
			lines: []string{
				"Finanzamt Musterstadt · Steuerstraße 1 · 12345 Musterstadt",
				"Datum 14. November 2026",
				"Betreff",
				"Einkommensteuerbescheid 2025",
			},
			want: "2026-11-14 Finanzamt Musterstadt Einkommensteuerbescheid 2025",
		},
		{
			name: "English long date and no sender",
			lines: []string{
				"November 14, 2026",
				"Notice of termination",
			},
			want: "2026-11-14 Notice of termination",
		},
		{
			name: "birth date and Datum below",
			lines: []string{
				"Name: Erika Beispiel",
				"Geburtsdatum: 01.02.1980",
				"Anschrift: Beispielweg 3",
				"",
				"Vertrag Nr. 77",
				"",
				"Datum: 14.11.2026",
			},
			want: "2026-11-14 Vertrag Nr. 77",
		},
		{
			name: "due date after issue",
			lines: []string{
				"Beispiel AG",
				"Musterstraße 5",
				"Rechnung",
				"Datum: 14.11.2026",
				"Zahlbar bis: 14.12.2026",
			},
			want: "2026-11-14 Beispiel AG Rechnung",
		},
		{
			name: "receipt from a shop",
			lines: []string{
				"Morgenladen Musterstadt GmbH",
				"Quittung",
				"14.11.2026",
				"Kaffee 2,50",
				"Summe 2,50",
			},
			want: "2026-11-14 Morgenladen Musterstadt GmbH Quittung",
		},
		{
			name: "page without anything to find",
			lines: []string{
				"",
				"Die Sonne scheint über dem Meer.",
				"Ein Spaziergang am Ufer.",
				"",
			},
			want: "",
		},
		{
			name: "only date is in the future",
			lines: []string{
				"Beispiel GmbH",
				"Angebot",
				"Datum: 2027-01-01",
			},
			want: "Beispiel GmbH Angebot",
		},
		{
			name: "date older than thirty years",
			lines: []string{
				"Krankenkasse Musterland",
				"14.11.1990",
				"Mahnung",
			},
			want: "Krankenkasse Musterland Mahnung",
		},
		{
			name: "OCR noise and control characters",
			lines: []string{
				"\x0bMuster\x07 GmbH · Hauptstraße 9 · 12345 Musterstadt",
				"Datum: 2026-11-14\t",
				"Rechnung / Kopie",
			},
			want: "2026-11-14 Muster GmbH Rechnung Kopie",
		},
		{
			name: "Datum on its own line with Kündigung",
			lines: []string{
				"Beispiel AG, Musterweg 1, 12345 Musterstadt",
				"Datum",
				"14.11.2026",
				"Betreff: Kündigung Mietvertrag",
			},
			want: "2026-11-14 Beispiel AG Kündigung Mietvertrag",
		},
		{
			name: "registered association sender",
			lines: []string{
				"Musikverein Musterstadt e. V.",
				"Datum: 14.11.2026",
				"Angebot für die Jahreshauptversammlung",
			},
			want: "2026-11-14 Musikverein Musterstadt e. V. Angebot für die Jahreshauptversammlung",
		},
		{
			name: "city authority with dotted date",
			lines: []string{
				"Stadt Musterstadt",
				"Datum: 15.11.2026",
				"Angebot",
			},
			want: "2026-11-15 Stadt Musterstadt Angebot",
		},
		{
			name: "English company with ISO date",
			lines: []string{
				"Example Ltd.",
				"2026-11-14",
				"Reminder",
			},
			want: "2026-11-14 Example Ltd. Reminder",
		},
		{
			name: "compound words and an older date above",
			lines: []string{
				"Stadtwerke Musterstadt",
				"Ihr Schreiben vom 02.10.2026",
				"Datum: 14.11.2026",
				"",
				"Stromrechnung 2026",
			},
			want: "2026-11-14 Stadtwerke Musterstadt Stromrechnung 2026",
		},
		{
			name: "a weight is no company",
			lines: []string{
				"2 kg Kartoffeln",
				"14.11.2026",
				"Der Tag war lang.",
			},
			want: "2026-11-14",
		},
		{
			name: "future date before Datum date",
			lines: []string{
				"Beispiel GmbH",
				"Termin: 2027-01-01",
				"Rechnung",
				"Datum: 14.11.2026",
			},
			want: "2026-11-14 Beispiel GmbH Rechnung",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Suggest(tt.lines, now)
			if got != tt.want {
				t.Errorf("Suggest = %q, want %q", got, tt.want)
			}
			if n := utf8.RuneCountInString(got); n > 100 {
				t.Errorf("Suggest is %d characters, want at most 100", n)
			}
			for _, r := range got {
				if unicode.IsControl(r) || r == '/' || r == '\n' || r == '\r' {
					t.Errorf("Suggest contains forbidden rune %q in %q", r, got)
				}
			}
		})
	}

	t.Run("long subject is cut to 100 characters", func(t *testing.T) {
		got := Suggest([]string{
			"Muster GmbH",
			"Datum: 2026-11-14",
			"Betreff: " + strings.Repeat("Ab ", 60),
		}, now)
		if n := utf8.RuneCountInString(got); n != 100 {
			t.Errorf("Suggest is %d characters, want 100: %q", n, got)
		}
		if !strings.HasPrefix(got, "2026-11-14 Muster GmbH ") {
			t.Errorf("Suggest = %q, want prefix %q", got, "2026-11-14 Muster GmbH ")
		}
	})
}
