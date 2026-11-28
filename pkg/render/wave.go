package render

import "strings"

// WaveOf returns the apply wave of a kind (docs/07 "Ordering within a
// phase"); unknown kinds (custom resources) are in wave 4.
func WaveOf(apiVersion, kind string) int {
	gk := kind
	if i := strings.Index(apiVersion, "/"); i >= 0 {
		gk = apiVersion[:i] + "/" + kind
	}
	if w, ok := waves[gk]; ok {
		return w
	}
	return 4
}

// MaxWave is the last apply wave.
const MaxWave = 7
