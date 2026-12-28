package mlx

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"testing"
)

func TestEngine_SingleFlightAndSum(t *testing.T) {
	eng := NewEngine(0)
	defer eng.Shutdown()

	var cleaned atomic.Bool
	eng.OnClose(func() { cleaned.Store(true) })

	var inFlight, maxInFlight atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := eng.Do(context.Background(), func() error {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)

				var s Scope
				defer s.Free()
				x := s.FromFloats([]float32{1, 2, 3, 4, 5, 6}, 2, 3)
				sum := s.Floats(s.Sum(x, 1, false))
				if len(sum) != 2 || math.Abs(float64(sum[0]-6)) > 1e-5 || math.Abs(float64(sum[1]-15)) > 1e-5 {
					t.Errorf("unexpected sum: %v", sum)
				}
				return nil
			})
			if err != nil {
				t.Errorf("Do: %v", err)
			}
		}()
	}
	wg.Wait()
	if maxInFlight.Load() != 1 {
		t.Fatalf("expected maxInFlight=1, got %d", maxInFlight.Load())
	}

	eng.Shutdown()
	if !cleaned.Load() {
		t.Fatal("expected OnClose cleanup to run")
	}
	if err := eng.Do(context.Background(), func() error { return nil }); err != ErrEngineClosed {
		t.Fatalf("expected ErrEngineClosed, got %v", err)
	}
}
