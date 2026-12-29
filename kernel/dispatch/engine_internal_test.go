package dispatch

import "testing"

func TestResponseIDExtractionFromBodyAndStreamHead(t *testing.T) {
	body := []byte(`{"id":"resp_body","object":"response","status":"completed","output":[]}`)
	if got := responseIDFromBody(body); got != "resp_body" {
		t.Fatalf("body response id = %q", got)
	}
	head := []byte("event: response.created\n" +
		"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_stream\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n")
	if got := responseIDFromStreamHead(head); got != "resp_stream" {
		t.Fatalf("stream response id = %q", got)
	}
}
