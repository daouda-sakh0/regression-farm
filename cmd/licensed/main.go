package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"regression-farm/internal/licensesrv"
)

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func main() {
	s := licensesrv.New(envInt("POOL_SIZE", 20), time.Duration(envInt("LEASE_TTL", 30))*time.Second, time.Now)
	go func() {
		for range time.Tick(time.Second) {
			s.Reap()
		}
	}()
	addr := ":8080"
	log.Printf("licensed listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, s.Handler()))
}
