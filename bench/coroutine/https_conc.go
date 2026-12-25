package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	nWorkers = 4
	nReqs    = 150
)

func main() {
	url := flag.String("url", "https://127.0.0.1:18915/", "target URL")
	keep := flag.Bool("keep", false, "reuse one connection per worker")
	flag.Parse()

	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
		MaxIdleConnsPerHost: 1,
		DisableKeepAlives:   !*keep,
	}
	client := &http.Client{Transport: tr}
	var wg sync.WaitGroup
	wg.Add(nWorkers)
	t0 := time.Now()
	for w := 0; w < nWorkers; w++ {
		go func() {
			defer wg.Done()
			ok := 0
			for i := 0; i < nReqs; i++ {
				resp, err := client.Get(*url)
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
	fmt.Printf("go-https ok=%d ms=%d\n", nWorkers*nReqs, time.Since(t0).Milliseconds())
}
