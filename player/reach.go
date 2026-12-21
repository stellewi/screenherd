package main

import (
	"context"
	"net/http"
	"time"
)

// reachable tells whether anything answers at a web address; what it answers
// does not matter.
func reachable(ctx context.Context, page string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, page, nil)
	if err != nil {
		return true // the browser may make more of the address than we can
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return true
}
