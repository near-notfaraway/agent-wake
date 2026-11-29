package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"agent-wake/internal/wake"
)

// call sends a command over the private socket and decodes the service response.
func call(dir, socket, method, path string, query url.Values, body []byte) (any, error) {
	unavailable := &wake.Problem{Code: "service_unavailable", Message: "could not reach the private foreground service"}
	if err := wake.CheckSocket(dir, socket); err != nil {
		return nil, unavailable
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	u := url.URL{Scheme: "http", Host: "unix", Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequest(method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer resp.Body.Close()
	var out struct {
		Data  json.RawMessage `json:"data"`
		Error *wake.Problem   `json:"error"`
	}
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&out); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, unavailable
	}
	if out.Error != nil {
		return nil, out.Error
	}
	if resp.StatusCode != http.StatusOK || len(out.Data) == 0 {
		return nil, unavailable
	}
	return out.Data, nil
}
