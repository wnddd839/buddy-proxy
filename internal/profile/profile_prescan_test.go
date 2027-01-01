package profile

import (
	"strings"
	"testing"
)

func TestScanProfileRowCountShapes(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"root-array", `[{}, {}, {}]`, 3},
		{"data-accounts", `{"code":0,"data":{"accounts":[{}, {}, {}]}}`, 3},
		{"data-array", `{"code":0,"data":[{}, {}]}`, 2},
		{"data-null", `{"code":0,"data":null}`, 0},
		{"root-accounts", `{"accounts":[{}, {}]}`, 2},
		{"single-object", `{"uid":"u-1"}`, 1},
		{"empty-object", `{}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := scanProfileRowCount([]byte(tc.body), maxProfileRows)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if got != tc.want {
				t.Fatalf("rows=%d want %d", got, tc.want)
			}
		})
	}
}

func TestScanProfileRowCountStopsOverLimit(t *testing.T) {
	rows := strings.Repeat(`{},`, maxProfileRows+5)
	body := `{"code":0,"data":{"accounts":[` + strings.TrimSuffix(rows, ",") + `]}}`
	got, err := scanProfileRowCount([]byte(body), maxProfileRows)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if got != maxProfileRows+1 {
		t.Fatalf("rows=%d want %d", got, maxProfileRows+1)
	}
}

func TestParseLargeTooManyRowsRejectedBeforeDecode(t *testing.T) {
	row := `{"uid":"u-1","nickname":"n"},`
	body := `{"code":0,"data":{"accounts":[` + strings.TrimSuffix(strings.Repeat(row, 3000), ",") + `]}}`
	if len(body) < profileScanThreshold {
		t.Fatalf("test body not above scan threshold: %d", len(body))
	}
	_, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
	pe, ok := err.(*Error)
	if !ok || pe.Code != CodeInvalidResponse || !strings.Contains(pe.Message, "too many") {
		t.Fatalf("err = %#v", err)
	}
}

func TestParseAtRowLimitAccepted(t *testing.T) {
	rows := make([]string, maxProfileRows)
	for i := range rows {
		rows[i] = `{"uid":"u-1","nickname":"n"}`
	}
	body := `{"code":0,"data":{"accounts":[` + strings.Join(rows, ",") + `]}}`
	p, err := Parse([]byte(body), FetchRequest{UserID: "u-1"}, true)
	if err != nil {
		t.Fatalf("parse at limit: %v", err)
	}
	if p.UID != "u-1" || len(p.Identities) != 1 {
		t.Fatalf("profile = %+v", p)
	}
}
