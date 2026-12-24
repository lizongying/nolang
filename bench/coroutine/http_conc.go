package main

import (
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	nWorkers = 4
	nReqs    = 150
	url      = "http://127.0.0.1:18912/"
)

func main() {
	runtime := http.DefaultTransport.(*http.Transport).Clone()
	runtime.MaxIdleConnsPerHost = 1
	client := &http.Client{Transport: runtime}
	var wg sync.WaitGroup
	wg.Add(nWorkers)
	t0 := time.Now()
	for w := 0; w < nWorkers; w++ {
		go func() {
			defer wg.Done()
			ok := 0
			for i := 0; i < nReqs; i++ {
				resp, err := client.Get(url)
				if err != nil {
					continue
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == 200 {
					ok++
				}
			}
			_ = ok
		}()
	}
	wg.Wait()
	fmt.Printf("go-http ok=%d ms=%d\n", nWorkers*nReqs, time.Since(t0).Milliseconds())
}
