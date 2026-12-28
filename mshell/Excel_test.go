package main

import (
	"encoding/xml"
	"strings"
	"testing"
)

func sheetFromXML(t *testing.T, sheetData string) *xlsxWorksheet {
	t.Helper()
	var ws xlsxWorksheet
	if err := xml.Unmarshal([]byte(`<worksheet><sheetData>`+sheetData+`</sheetData></worksheet>`), &ws); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return &ws
}

func TestWorksheetToRowsBounds(t *testing.T) {
	cases := []struct {
		name    string
		xml     string
		wantErr string
	}{
		{"negative row", `<row r="-5"><c r="A1"><v>1</v></c></row>`, "invalid row number -5"},
		{"row past limit", `<row r="1048577"><c r="A1"><v>1</v></c></row>`, "invalid row number 1048577"},
		{"last row", `<row r="1048576"><c r="A1048576"><v>1</v></c></row>`, ""},
		{"last column", `<row r="1"><c r="XFD1"><v>1</v></c></row>`, ""},
		{"column past limit", `<row r="1"><c r="XFE1"><v>1</v></c></row>`, "invalid column"},
		{"overflowing column", `<row r="1"><c r="AAAAAAAAAAAAAAAAAAAA1"><v>1</v></c></row>`, "invalid column"},
		{"sparse cells over cap", `<row r="1"><c r="A1"><v>1</v></c></row><row r="1000000"><c r="ZZ1000000"><v>1</v></c></row>`, "cell limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := worksheetToRows(sheetFromXML(t, tc.xml), nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

// tests/success/parse_excel.msh reads a workbook Excel wrote, which has no
// strings of these two kinds: text in the cell itself, and text a formula gives.
func TestWorksheetInlineAndFormulaStrings(t *testing.T) {
	rows, err := worksheetToRows(sheetFromXML(t, `<row r="1"><c r="A1" t="inlineStr"><is><t>inline</t></is></c><c r="B1" t="str"><f>UPPER("ok")</f><v>OK</v></c></row>`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := rows.ToJson(); got != `[["inline", "OK"]]` {
		t.Errorf("got %s", got)
	}
}
