package releasetrust

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json/v2"
	"encoding/pem"
	"io"
	"os"
	"testing"
)

// The vectors are the NIST ACVP SLH-DSA-SHA2-128s external pure sigVer group
// shipped in circl v1.6.4; the file records the source file digests.
func TestSLHDSAKnownAnswers(t *testing.T) {
	file, err := os.Open("testdata/slhdsa-sha2-128s-sigver.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(unzipped)
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Source       string            `json:"source"`
		SourceSHA256 map[string]string `json:"source_sha256"`
		Tests        []struct {
			TcID      int    `json:"tc_id"`
			Passed    bool   `json:"passed"`
			PK        string `json:"pk"`
			Message   string `json:"message"`
			Context   string `json:"context"`
			Signature string `json:"signature"`
		} `json:"tests"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	decode := func(value string) []byte {
		out, err := hex.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	accepted := 0
	for _, v := range vectors.Tests {
		block := &pem.Block{Type: "PUBLIC KEY", Bytes: append(bytes.Clone(slhdsaSPKIPrefix), decode(v.PK)...)}
		key, err := parsePQKey(AlgorithmSLHDSA128s, pem.EncodeToMemory(block))
		if err != nil {
			t.Fatalf("tc %d: %v", v.TcID, err)
		}
		message, signature, context := decode(v.Message), decode(v.Signature), decode(v.Context)
		if got := verifySLHDSA(key.slhdsa, message, signature, context); got != v.Passed {
			t.Fatalf("tc %d: verify = %t, want %t", v.TcID, got, v.Passed)
		}
		if !v.Passed {
			continue
		}
		accepted++
		other := append(bytes.Clone(context), 'x')
		if verifySLHDSA(key.slhdsa, message, signature, other) {
			t.Fatalf("tc %d: accepted under another context", v.TcID)
		}
	}
	if len(vectors.Tests) != 14 || accepted != 2 {
		t.Fatalf("vector set changed: %d tests, %d passing", len(vectors.Tests), accepted)
	}
}
