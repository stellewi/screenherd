package main

import (
	"testing"
	"time"
)

// feed gives a flow one byte count every two seconds, as the reconcile loop
// does, and returns what it said each time.
func feed(f *flow, start time.Time, counts ...int64) (out []bool, end time.Time) {
	end = start
	for _, c := range counts {
		out = append(out, f.step(c, end))
		end = end.Add(2 * time.Second)
	}
	return out, end
}

func same(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestFlow(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		counts []int64
		want   []bool
	}{
		{"a camera that sends counts after two readings that grew",
			[]int64{0, 100, 200, 300}, []bool{false, false, true, true}},
		{"a camera that answers and never sends does not count",
			[]int64{0, 0, 0, 0, 0, 0}, []bool{false, false, false, false, false, false}},
		{"a handful of bytes at each new attempt is not video",
			[]int64{0, 300, 300, 300, 300, 300, 300, 0, 300, 300, 300, 300, 300, 300},
			[]bool{false, false, false, false, false, false, false, false, false, false, false, false, false, false}},
		{"a camera that stops is dropped once it has been silent for a while",
			[]int64{0, 100, 200, 300, 300, 300, 300, 300, 300}, []bool{false, false, true, true, true, true, true, true, false}},
		{"one late reading does not drop a camera",
			[]int64{0, 100, 200, 200, 300, 400}, []bool{false, false, true, true, true, true}},
		{"a camera that comes back must be seen to send again",
			[]int64{0, 100, 200, 200, 200, 200, 200, 200, 300, 400}, []bool{false, false, true, true, true, true, true, false, false, true}},
		{"the relay counting from zero again does not drop a camera that goes on sending",
			[]int64{0, 1000, 2000, 50, 150, 250}, []bool{false, false, true, true, true, true}},
	} {
		got, _ := feed(&flow{}, t0, c.counts...)
		if !same(got, c.want) {
			t.Errorf("%s:\n counts %v\n got    %v\n want   %v", c.name, c.counts, got, c.want)
		}
	}
}
