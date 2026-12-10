// hybridget fetches one page from a strict-profile Hikyo listener. A fresh
// install requires TLS 1.3 with X25519MLKEM768, which the hosted runner's curl
// (OpenSSL 3.0) cannot offer.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

func main() {
	caFile := flag.String("cacert", "", "PEM file of the only trusted authority")
	flag.Parse()
	if err := run(context.Background(), *caFile, flag.Arg(0), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "hybridget:", err)
		os.Exit(1)
	}
}

// run writes the HTML document at url to out and fails on any status but 200.
func run(ctx context.Context, caFile, url string, out io.Writer) error {
	// A plain-HTTP answer would pass the probe without any handshake.
	if !strings.HasPrefix(url, "https://") {
		return errors.New("only https URLs are probed")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	config := &tls.Config{RootCAs: x509.NewCertPool()}
	if !config.RootCAs.AppendCertsFromPEM(pem) {
		return errors.New("no certificate in --cacert")
	}
	tlspolicy.ProfileStrict.Apply(config)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: config, DisableKeepAlives: true},
		// A redirect is a non-200 answer, never a second hop to somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	// Hikyo serves its SPA only for an explicit HTML Accept header.
	request.Header.Set("Accept", "text/html")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", response.StatusCode)
	}
	_, err = io.Copy(out, response.Body)
	return err
}
