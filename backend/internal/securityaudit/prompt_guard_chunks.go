package securityaudit

import (
	"context"
	"sync"
)

const guardChunkConcurrency = 4

// Finish the first prioritized input before starting any other chunk. Remaining
// chunks share the caller's total deadline and the evaluator's node capacity.
func scanGuardChunks(ctx context.Context, count int, scan func(context.Context, int, bool) (*NormalizedResult, error)) ([]*NormalizedResult, error) {
	first, err := scan(ctx, 0, false)
	if err != nil {
		return nil, err
	}
	if first.Action == ActionBlock || count == 1 {
		return []*NormalizedResult{first}, nil
	}
	parallelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]*NormalizedResult, count)
	results[0] = first
	var mu sync.Mutex
	next := 1
	var terminalErr error
	blocked := false
	workers := count - 1
	if workers > guardChunkConcurrency {
		workers = guardChunkConcurrency
	}
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if parallelCtx.Err() != nil || next >= count {
					mu.Unlock()
					return
				}
				index := next
				next++
				mu.Unlock()
				result, scanErr := scan(parallelCtx, index, true)
				mu.Lock()
				if scanErr != nil {
					if terminalErr == nil && !blocked {
						terminalErr = scanErr
						cancel()
					}
				} else {
					results[index] = result
					if result.Action == ActionBlock {
						blocked = true
						cancel()
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if blocked {
		complete := make([]*NormalizedResult, 0, count)
		for _, result := range results {
			if result != nil {
				complete = append(complete, result)
			}
		}
		return complete, nil
	}
	if terminalErr != nil {
		return nil, terminalErr
	}
	if ctx.Err() != nil {
		return nil, guardContextError(ctx)
	}
	return results, nil
}
