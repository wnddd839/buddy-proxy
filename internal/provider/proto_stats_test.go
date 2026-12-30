package provider

import (
	"crypto/tls"
	"net/http"
	"testing"
)

func TestProtoStatsRecordsResponseProtocols(t *testing.T) {
	c := &Client{}
	c.recordResponseProto(&http.Response{Proto: "HTTP/2.0"})
	c.recordResponseProto(&http.Response{Proto: "HTTP/2.0"})
	c.recordResponseProto(&http.Response{Proto: "HTTP/1.1", TLS: &tls.ConnectionState{NegotiatedProtocol: "http/1.1"}})
	c.recordResponseProto(&http.Response{Proto: "HTTP/1.1", TLS: &tls.ConnectionState{NegotiatedProtocol: "evil\nproto"}})
	stats := c.ProtoStats()
	if stats["HTTP/2.0"] != 2 || stats["HTTP/1.1|alpn=http/1.1"] != 1 || stats["HTTP/1.1|alpn=other"] != 1 {
		t.Fatalf("stats = %v", stats)
	}
	stats["HTTP/2.0"] = 99
	if again := c.ProtoStats(); again["HTTP/2.0"] != 2 {
		t.Fatalf("ProtoStats must return a copy: %v", again)
	}
	if empty := (&Client{}).ProtoStats(); empty == nil || len(empty) != 0 {
		t.Fatalf("empty stats = %v", empty)
	}
}
