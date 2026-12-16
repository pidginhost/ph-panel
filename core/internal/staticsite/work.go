package staticsite

import (
	"context"
	"errors"
	"sync"
)

var errStopped = errors.New("the panel is stopping")

// work is what a Service does beyond its requests. Stopping ends it, so
// that a panel that stops gives back what it holds and the next one goes on.
type work struct {
	mu      sync.Mutex
	stopped chan struct{}
	running *sync.WaitGroup
}

func newWork() work {
	return work{stopped: make(chan struct{}), running: &sync.WaitGroup{}}
}

// start returns a context with the values of ctx that ends with stop, not
// with ctx. The caller calls end when the work is done.
func (w *work) start(ctx context.Context) (_ context.Context, end func(), _ error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.stopped:
		return nil, nil, errStopped
	default:
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	w.running.Go(func() {
		defer cancel()
		select {
		case <-w.stopped:
			cancel()
			<-done
		case <-done:
		}
	})
	return ctx, sync.OnceFunc(func() { close(done) }), nil
}

func (w *work) stop(ctx context.Context) error {
	w.mu.Lock()
	select {
	case <-w.stopped:
	default:
		close(w.stopped)
	}
	w.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		w.running.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop ends the work that goes on without its request, gives back what it
// held and waits for that until ctx ends. Nothing new starts after it.
func (s *Service) Stop(ctx context.Context) error { return s.work.stop(ctx) }
