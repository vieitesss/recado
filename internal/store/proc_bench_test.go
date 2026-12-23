package store

import (
	"os"
	"testing"
	"time"
)

// BenchmarkLive5000 asks Live of a whole large registry, by what each entry
// makes it look at.
func BenchmarkLive5000(b *testing.B) {
	self := os.Getpid()
	for _, c := range []struct {
		name  string
		entry Agent
	}{
		{"gone", Agent{PID: deadPID, ProcStart: "an-earlier-process"}},
		{"running", Agent{PID: self, ProcStart: ProcessStartID(self)}},
		{"running-without-identifier", Agent{PID: self, Started: time.Now()}},
	} {
		agents := make([]Agent, 5000)
		for i := range agents {
			agents[i] = c.entry
		}
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				for _, a := range agents {
					a.Live()
				}
			}
		})
	}
}
