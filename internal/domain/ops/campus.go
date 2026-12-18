package ops

import (
	"encoding/json"
	"fmt"
)

// Campus is the campus area on the map image, for showing which bikes stand
// outside it (F21). Nothing is blocked there: returns and reservations go on.
// The zero value has no boundary and contains everything.
type Campus struct {
	boundary []point // corners in order; the last one joins the first
}

// point is a position in map pixels, like the bikes' map position.
type point struct{ x, y int }

// ParseCampus reads the boundary from the campus map description
// (web/src/campus/campus-map.json):
//
//	{"boundary": [[20, 20], [780, 20], [780, 540], [20, 540]]}
//
// The other fields belong to the screen. Without a right boundary the file is
// refused, so no bike is silently shown on the wrong side.
func ParseCampus(raw []byte) (Campus, error) {
	var f struct {
		Boundary [][]int `json:"boundary"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return Campus{}, fmt.Errorf("not a campus map description: %w", err)
	}
	if len(f.Boundary) < 3 {
		return Campus{}, fmt.Errorf("boundary has %d points, needs at least 3", len(f.Boundary))
	}
	c := Campus{boundary: make([]point, 0, len(f.Boundary))}
	for i, p := range f.Boundary {
		if len(p) != 2 {
			return Campus{}, fmt.Errorf("boundary[%d] %v: must be [x, y]", i, p)
		}
		c.boundary = append(c.boundary, point{p[0], p[1]})
	}
	return c, nil
}

// Contains reports whether the map position is on the campus. A position on
// the boundary itself is.
func (c Campus) Contains(x, y int) bool {
	if len(c.boundary) == 0 {
		return true
	}
	// Even-odd rule: a ray from the position to the right crosses the boundary
	// an odd number of times exactly when the position is inside. Whole numbers
	// only, so the edges are exact.
	inside := false
	a := c.boundary[len(c.boundary)-1]
	for _, b := range c.boundary {
		side := (b.x-a.x)*(y-a.y) - (b.y-a.y)*(x-a.x) // 0: on the line through a and b
		if side == 0 && between(x, a.x, b.x) && between(y, a.y, b.y) {
			return true
		}
		if (a.y > y) != (b.y > y) && (side > 0) == (b.y > a.y) {
			inside = !inside
		}
		a = b
	}
	return inside
}

func between(v, a, b int) bool { return min(a, b) <= v && v <= max(a, b) }
