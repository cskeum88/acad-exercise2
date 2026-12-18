package ops_test

import (
	"strings"
	"testing"

	"campusmobility/internal/domain/ops"
)

func campus(t *testing.T, raw string) ops.Campus {
	t.Helper()
	c, err := ops.ParseCampus([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCampusContains(t *testing.T) {
	// A U: the gap between its arms (x 40-60, y 0-60) is not campus.
	const u = `{"boundary": [[0,0],[40,0],[40,60],[60,60],[60,0],[100,0],[100,100],[0,100]]}`
	// The same U with its corners listed the other way round.
	const uBackwards = `{"boundary": [[0,100],[100,100],[100,0],[60,0],[60,60],[40,60],[40,0],[0,0]]}`
	const diamond = `{"boundary": [[50,0],[100,50],[50,100],[0,50]]}`
	tests := []struct {
		name, raw string
		x, y      int
		want      bool
	}{
		{"inside the left arm", u, 20, 30, true},
		{"inside the right arm", u, 80, 30, true},
		{"inside below the gap", u, 50, 80, true},
		{"in the gap: outside although surrounded", u, 50, 30, false},
		{"on the bottom of the gap", u, 50, 60, true},
		{"just above the bottom of the gap", u, 50, 59, false},
		{"on the side of the gap", u, 40, 30, true},
		{"on a corner", u, 100, 100, true},
		{"on the outer edge", u, 0, 50, true},
		{"one pixel outside the edge", u, -1, 50, false},
		{"level with the top edges but beyond them", u, 101, 0, false},
		{"level with the top edges, between them", u, 50, 0, false},
		{"left of the campus, level with a corner", u, -10, 60, false},
		{"left of the campus, level with the bottom edge", u, -10, 100, false},
		{"far outside the picture", u, -5000, 9000, false},

		{"inside, level with two corners", diamond, 50, 50, true},
		{"outside, level with two corners", diamond, -10, 50, false},
		{"outside, level with the top corner", diamond, 10, 0, false},
		{"on a sloping edge", diamond, 25, 25, true},
		{"one pixel outside a sloping edge", diamond, 24, 25, false},
		{"one pixel inside a sloping edge", diamond, 26, 25, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := campus(t, tt.raw).Contains(tt.x, tt.y); got != tt.want {
				t.Errorf("Contains(%d, %d) = %v, want %v", tt.x, tt.y, got, tt.want)
			}
			if tt.raw == u {
				if got := campus(t, uBackwards).Contains(tt.x, tt.y); got != tt.want {
					t.Errorf("corners the other way round: Contains(%d, %d) = %v, want %v", tt.x, tt.y, got, tt.want)
				}
			}
		})
	}
}

func TestCampusWithoutBoundaryContainsEverything(t *testing.T) {
	for _, p := range [][2]int{{0, 0}, {-5000, 9000}} {
		if !(ops.Campus{}).Contains(p[0], p[1]) {
			t.Errorf("the zero value does not contain %v", p)
		}
	}
}

func TestParseCampus(t *testing.T) {
	// The screen's own fields do not matter here.
	c := campus(t, `{"label": "지도", "width": 800, "reference": [{"lat": 37.5}], "boundary": [[0,0],[10,0],[0,10]]}`)
	if !c.Contains(2, 2) || c.Contains(9, 9) {
		t.Error("the boundary was not read")
	}

	for _, tt := range []struct{ name, raw, want string }{
		{"not JSON", `boundary`, "not a campus map description"},
		{"empty file", ``, "not a campus map description"},
		{"no boundary", `{"width": 800}`, "boundary has 0 points"},
		{"two points", `{"boundary": [[0,0],[10,0]]}`, "boundary has 2 points, needs at least 3"},
		{"a point without y", `{"boundary": [[0,0],[10],[0,10]]}`, "boundary[1] [10]"},
		{"a point with three numbers", `{"boundary": [[0,0],[10,0],[0,10,5]]}`, "boundary[2] [0 10 5]"},
		{"points of another shape", `{"boundary": [{"x":0,"y":0},{"x":10,"y":0},{"x":0,"y":10}]}`, "boundary"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ops.ParseCampus([]byte(tt.raw)); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want one naming %q", err, tt.want)
			}
		})
	}
}
