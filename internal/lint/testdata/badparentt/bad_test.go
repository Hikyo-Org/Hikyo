package badparentt

import (
	"sync"
	"testing"
)

type fixture struct{}

func helper(tb testing.TB)             { tb.Fatal("x") }
func skips(t *testing.T)               { t.Skipf("x") }
func stops(t *testing.T)               { t.FailNow() }
func indirect(t *testing.T)            { helper(t) }
func generic[V any](t *testing.T, _ V) { t.Fatalf("x") }
func (fixture) run()                   {}
func receiver(t *testing.T) fixture    { t.Fatal("x"); return fixture{} }
func (fixture) method(t *testing.T)    { t.SkipNow() }
func must(t *testing.T) *testing.T     { t.Fatal("x"); return t }
func logs(t *testing.T)                { t.Log("x") }

// recurses never ends the test, and must not send the analyzer round in circles.
func recurses(t *testing.T) { recurses(t) }

type fataler struct{}

func (fataler) Fatal(...any) {}

// other calls Fatal on something that is not the test.
func other(t *testing.T) { fataler{}.Fatal(t.Name()) }

func TestGoroutineHandoff(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		helper(t)           // want "helper can end the test from this goroutine"
		skips(t)            // want "skips can end the test from this goroutine"
		stops(t)            // want "stops can end the test from this goroutine"
		indirect(t)         // want "indirect can end the test from this goroutine"
		generic(t, 1)       // want "generic can end the test from this goroutine"
		fixture{}.method(t) // want "method can end the test from this goroutine"
		logs(t)
		recurses(t)
		other(t)
		t.Run("own", func(t *testing.T) { helper(t) })
	}()
	go func(t *testing.T) {
		defer wg.Done()
		helper(t) // want "helper can end the test from this goroutine"
	}(t)
	go func() {
		defer wg.Done()
		inner := make(chan struct{})
		go func() {
			defer close(inner)
			helper(t) // want "helper can end the test from this goroutine"
		}()
		<-inner
	}()
	go indirect(t)                       // want "indirect can end the test from this goroutine"
	go func() { go logs(must(t)) }()     // want "must can end the test from this goroutine"
	go func() { go receiver(t).run() }() // want "receiver can end the test from this goroutine"
	wg.Go(func() { t.Fatal("x") })       // want "Fatal ends the test from this goroutine"
	wg.Go(func() { t.Log("x") })
	wg.Go(func() { indirect(t) }) // want "indirect can end the test from this goroutine"
	helper(t)
	wg.Wait()
}
