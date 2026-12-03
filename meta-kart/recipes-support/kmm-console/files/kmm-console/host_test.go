package main

import (
	"os"
	"strings"
	"testing"
)

func TestHostAllowed(t *testing.T) {
	me, _ := os.Hostname()
	me = strings.ToLower(me)
	ok := []string{"100.64.0.1", "100.64.0.1:8080", "[fd7a:115c:a1e0::1]:80", "localhost:8080", me, me + ":80", me + ".tail1234.ts.net", me + ".tail1234.ts.net."}
	ng := []string{"evil.example.com", "evil.example.com:80", me + ".evil.example.com", "x" + me, "100.64.0.1.evil.example.com", ""}
	for _, h := range ok {
		if !hostAllowed(h) {
			t.Errorf("%q should be allowed", h)
		}
	}
	for _, h := range ng {
		if hostAllowed(h) {
			t.Errorf("%q should be refused", h)
		}
	}
}

func TestParseManifest(t *testing.T) {
	sha := strings.Repeat("a", 64)
	base := "FORMAT=1\nMACHINE=m\nVERSION=v\nBOOT_SHA256=" + sha + "\nROOT_SHA256=" + sha + "\nROOT_SIZE=10\n"
	if _, err := parseManifest(strings.NewReader(base + "BOOT_SIZE=268435456\n")); err != nil {
		t.Errorf("256 MiB BOOT should pass: %v", err)
	}
	for _, bad := range []string{"BOOT_SIZE=268435457\n", "BOOT_SIZE=0\n", "BOOT_SIZE=x\n", ""} {
		if _, err := parseManifest(strings.NewReader(base + bad)); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if _, err := parseManifest(strings.NewReader(strings.Replace(base, "FORMAT=1", "FORMAT=2", 1) + "BOOT_SIZE=1\n")); err == nil {
		t.Error("FORMAT=2 should be refused")
	}
}
