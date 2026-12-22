// SPDX-License-Identifier: AGPL-3.0-or-later

package cups

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const testPPD = `*PPD-Adobe: "4.3"
*FormatVersion: "4.3"
*Manufacturer: "Virtual"
*ModelName: "Virtual MFC"
*% a comment line
*OpenUI *PageSize/Media Size: PickOne
*OrderDependency: 10 AnySetup *PageSize
*DefaultPageSize: A4
*PageSize A4/A4: "<</PageSize[595.28 841.89]/ImagingBBox null>>setpagedevice"
*PageSize A4.Borderless/A4 Borderless: "<</PageSize[595.28 841.89]/ImagingBBox null>>setpagedevice"
*PageSize Letter/Letter: "<</PageSize[612 792]/ImagingBBox null>>setpagedevice"
*PageSize Letter.Borderless/Letter Borderless: "<</PageSize[612 792]/ImagingBBox null>>setpagedevice"
*PageSize skra-99x210.Borderless/Mine: "<</PageSize[280.63 595.28]>>setpagedevice"
*fr.PageSize A4.Borderless/A4 sans marges: "<</PageSize[595.28 841.89]>>setpagedevice"
*CloseUI: *PageSize
*OpenUI *InputSlot/Paper Source: PickOne
*OrderDependency: 10 AnySetup *InputSlot
*DefaultInputSlot: "Auto"
*InputSlot Tray1/Tray 1: ""
*InputSlot Auto/Automatic: ""
*InputSlot Tray2: "<</MediaPosition 21>>setpagedevice"
*en_US.InputSlot Tray2/Tray 2: ""
*InputSlot Rear: ""
*de.InputSlot Tray9/Fach 9: ""
*CloseUI: *InputSlot
*OpenUI *MediaType/Media Type: PickOne
*OrderDependency: 10 AnySetup *MediaType
*DefaultMediaType: Plain
*MediaType Glossy/Glossy Photo: ""
*MediaType Plain/Plain Paper: ""
*CloseUI: *MediaType
*PaperDimension A4: "595.28 841.89"
*PaperDimension A4.Borderless: "595.28 841.89"
*PaperDimension skra-99x210.Borderless: "280.63 595.28"
*PaperDimension Letter: "612 792"
*PaperDimension Letter.Borderless: "612 792"
`

func TestQueueOptionsFromPPD(t *testing.T) {
	var path, auth string
	sock := fake(t, func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.EscapedPath(), r.Header.Get("Authorization")
		io.WriteString(w, testPPD)
	})
	got, err := New(sock, "mika").Options(context.Background(), "Virtual MFC")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/printers/Virtual%20MFC.ppd" {
		t.Errorf("path = %q, want /printers/Virtual%%20MFC.ppd", path)
	}
	if auth != "PeerCred mika" {
		t.Errorf("Authorization = %q", auth)
	}
	wantTrays := []Choice{{"Auto", "Automatic"}, {"Tray1", "Tray 1"}, {"Tray2", "Tray 2"}, {"Rear", "Rear"}}
	if !reflect.DeepEqual(got.Trays, wantTrays) {
		t.Errorf("Trays = %+v, want %+v", got.Trays, wantTrays)
	}
	wantTypes := []Choice{{"Plain", "Plain Paper"}, {"Glossy", "Glossy Photo"}}
	if !reflect.DeepEqual(got.Types, wantTypes) {
		t.Errorf("Types = %+v, want %+v", got.Types, wantTypes)
	}
	for media, want := range map[string]string{
		"iso_a4_210x297mm": "A4.Borderless", "na_letter_8.5x11in": "Letter.Borderless",
		"iso_a5_148x210mm": "", "custom_mine_210x99mm": "skra-99x210.Borderless",
		"": "", "iso_a4": "", "a_xmm": "", "a_-210x297mm": "", "a_NaNx297mm": "",
	} {
		if name := got.BorderlessFor(media); name != want {
			t.Errorf("BorderlessFor(%q) = %q, want %q", media, name, want)
		}
	}
}

func TestQueueOptionsWithoutPPD(t *testing.T) {
	for name, status := range map[string]int{"not found": http.StatusNotFound, "empty": http.StatusOK} {
		sock := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		})
		got, err := New(sock, "mika").Options(context.Background(), "q")
		if err != nil {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		if len(got.Trays) != 0 || len(got.Types) != 0 || len(got.Borderless) != 0 {
			t.Errorf("%s: options = %+v, want empty", name, got)
		}
	}
}

func TestQueueOptionsRefusesAHugePPD(t *testing.T) {
	sock := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Repeat([]byte("*PageSize A4/A4: \"\"\n"), (4<<20)/20+1))
	})
	_, err := New(sock, "mika").Options(context.Background(), "q")
	if err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Errorf("err = %v, want a PPD over 4 MiB", err)
	}
}

func TestQueueOptionsBadPPDDoesNotPanic(t *testing.T) {
	bad := strings.Join([]string{
		"not a ppd at all",
		"*OpenUI",
		"*InputSlot",
		"*InputSlot Tray/Tray: \"unclosed",
		"*DefaultInputSlot: \"Auto",
		"*PaperDimension A4: \"wide tall\"",
		"*PaperDimension A4.Borderless: \"\"",
		"*PageSize A4.Borderless/\xff: \"\"",
		"*:",
	}, "\r\n")
	sock := fake(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, bad) })
	got, err := New(sock, "mika").Options(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Trays) != 1 || got.Trays[0].Value != "Tray" || got.Trays[0].Label != "Tray" {
		t.Errorf("Trays = %+v, want the one readable tray", got.Trays)
	}
	if len(got.Types) != 0 || len(got.Borderless) != 0 {
		t.Errorf("options = %+v, want no types or borderless", got)
	}
}

// A quoted value may run over several lines, and a line inside it is no
// keyword, whatever it looks like.
func TestQueueOptionsLongValues(t *testing.T) {
	for _, eol := range []string{"\n", "\r\n"} {
		got := ReadOptions([]byte(strings.ReplaceAll(`*InputSlot Tray1/Tray 1: "
*InputSlot Ghost/Ghost: 1
*DefaultInputSlot: Tray2
"
*End
*InputSlot Tray2/Tray 2: ""
*DefaultInputSlot: Tray1
*PageSize A4.Borderless: ""
*PaperDimension A4.Borderless: "595.28
841.89"
*End
`, "\n", eol)))
		if want := []Choice{{"Tray1", "Tray 1"}, {"Tray2", "Tray 2"}}; !reflect.DeepEqual(got.Trays, want) {
			t.Errorf("Trays = %+v, want %+v", got.Trays, want)
		}
		if len(got.Borderless) != 1 {
			t.Errorf("Borderless = %+v, want A4", got.Borderless)
		}
	}
}
