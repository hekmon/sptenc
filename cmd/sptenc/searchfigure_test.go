package main

import "testing"

// TestFormatSearchFigure: a mean, a standard deviation or a ratio of the search summary is printed
// with two decimals, rounded to the nearest, its zeros kept.
func TestFormatSearchFigure(t *testing.T) {
	for _, tc := range []struct {
		in   float64
		want string
	}{
		{40.666666666666664, "40.67"},
		{5.773502691896258, "5.77"},
		{44, "44.00"},
		{3.0 / 2.0, "1.50"},
		{1.0 / 3.0, "0.33"},
		{0, "0.00"},
	} {
		if got := formatSearchFigure(tc.in); got != tc.want {
			t.Errorf("formatSearchFigure(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
