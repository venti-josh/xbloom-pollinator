package brewlog

import "testing"

func TestThin(t *testing.T) {
	s := Samples{
		Water: []Reading{{0, 0}, {400, 1}, {900, 2}, {1100, 3}, {5200, 9}},
		Cup:   []Reading{{950, 0.5}, {5900, 4}},
	}
	rows := s.Thin(1000)
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	if r := rows[0]; r.MS != 950 || *r.Water != 2 || *r.Cup != 0.5 {
		t.Errorf("first = %+v", r)
	}
	if r := rows[1]; r.MS != 1100 || *r.Water != 3 || r.Cup != nil {
		t.Errorf("second = %+v", r)
	}
	if r := rows[2]; r.MS != 5900 || *r.Water != 9 || *r.Cup != 4 {
		t.Errorf("third = %+v", r)
	}
	if rows := (Samples{}).Thin(1000); rows == nil || len(rows) != 0 {
		t.Errorf("no samples: %+v", rows)
	}
}
