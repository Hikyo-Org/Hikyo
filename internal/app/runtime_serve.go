package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
)

// bannerOrigin swaps a derived port 0, never a place to open, for the bound
// port. An explicit origin is the operator's own.
func bannerOrigin(origin string, explicit bool, address string) string {
	if _, port, err := net.SplitHostPort(address); err == nil && !explicit && strings.HasSuffix(origin, ":0") {
		return strings.TrimSuffix(origin, "0") + port
	}
	return origin
}

// writeDevBanner tells a first-time evaluator what the structured logs do not:
// where to go, and how to get an account.
func writeDevBanner(w io.Writer, origin, dir, binary string) {
	_, _ = fmt.Fprintf(w, "\nHikyo development server is ready. Open %s\nFirst run? Create the administrator in another terminal, from this server's directory %s\nand with the same HIKYO_* settings (datastore, root key):\n  %s admin --dev create --username <name>\n\n", origin, dir, binary)
}

func (o *ownerRuntime) serve(ctx context.Context, ready func()) error {
	defer o.server.db.Close()
	o.changeMu.Lock()
	o.mu.Lock()
	o.workerContext = ctx
	o.current.start(ctx)
	o.serving = true
	o.served = true
	o.startEndpoint(o.publicEndpoint)
	o.startEndpoint(o.operationalEndpoint)
	if o.cliServer != nil {
		o.endpointWG.Add(1)
		go func() {
			defer o.endpointWG.Done()
			select {
			case o.endpointErrors <- endpointError{err: o.cliServer.Serve(o.server.cliLn)}:
			default:
			}
		}()
	}
	address, operationalAddress := o.publicEndpoint.listener.Addr().String(), o.operationalEndpoint.listener.Addr().String()
	cfg := o.current.graph.cfg
	o.mu.Unlock()
	o.changeMu.Unlock()
	configCtx, stopConfig := context.WithCancel(ctx)
	configDone := make(chan struct{})
	go func() { defer close(configDone); o.selfConfig.Run(configCtx) }()
	o.server.log.Info("server ready", "version", Version, "addr", address, "operational_addr", operationalAddress)
	diagnostics.Printf(ctx, 1, "Server is accepting requests")
	if cfg.Dev {
		dir, _ := os.Getwd() // shortcut: an unreadable cwd leaves the path blank, the sentence still names it.
		writeDevBanner(os.Stderr, bannerOrigin(cfg.ExternalOrigin, cfg.ExternalOriginExplicit, address), dir, os.Args[0])
	}
	if ready != nil {
		ready()
	}
	var serveErr error
wait:
	for {
		select {
		case failed := <-o.endpointErrors:
			// An endpoint retired since it failed (a superseded probe socket, say)
			// says nothing about the servers now running.
			if failed.endpoint != nil && failed.endpoint.retired.Load() {
				continue
			}
			serveErr = failed.err
			break wait
		case <-ctx.Done():
			break wait
		}
	}
	// No installer may transfer endpoint ownership after shutdown snapshots
	// the active sockets. The coordinator owns and disposes uncommitted ones.
	stopConfig()
	<-configDone
	o.changeMu.Lock()
	o.mu.Lock()
	o.transitioning = true
	o.serving = false
	public, operational := o.publicEndpoint, o.operationalEndpoint
	public.retired.Store(true)
	operational.retired.Store(true)
	o.mu.Unlock()
	servers := []*managedHTTPServer{public.server, operational.server}
	if o.cliServer != nil {
		servers = append(servers, o.cliServer)
	}
	shutdownErr := shutdownHTTPServers(5*time.Second, servers...)
	o.endpointWG.Wait()
	o.changeMu.Unlock()
	o.stop()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.Join(serveErr, shutdownErr)
	}
	return shutdownErr
}
