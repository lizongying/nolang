package main

import (
	"fmt"
	"runtime"
	"sync"
	"time"
)

const (
	nTasks = 50
	nYield = 2000
)

func main() {
	runtime.GOMAXPROCS(1)
	var wg sync.WaitGroup
	wg.Add(nTasks)
	t0 := time.Now()
	for i := 0; i < nTasks; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < nYield; j++ {
				runtime.Gosched()
			}
		}()
	}
	wg.Wait()
	fmt.Printf("go-yield us=%d\n", time.Since(t0).Microseconds())
}
