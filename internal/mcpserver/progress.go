package mcpserver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// progressEvery is how often a running tool call reports progress.
var progressEvery = 15 * time.Second

// keepWaiting makes clients wait for long tool calls such as a 2-minute
// console_expect. Over HTTP the response to a call starts with its first
// message, so a silent call sends nothing until it ends, and clients give up
// on a request that sends no first byte for about a minute. When the client
// gave the call a progress token, a progress notification is sent every
// progressEvery while the call runs.
func keepWaiting(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		ss, _ := req.GetSession().(*mcp.ServerSession)
		p, _ := req.GetParams().(interface{ GetProgressToken() any })
		if ss == nil || p == nil || p.GetProgressToken() == nil {
			return next(ctx, method, req)
		}
		token := p.GetProgressToken()
		done := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			tick := time.NewTicker(progressEvery)
			defer tick.Stop()
			for {
				select {
				case <-done:
					return
				case <-ctx.Done():
					return
				case now := <-tick.C:
					waited := now.Sub(start)
					_ = ss.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
						ProgressToken: token,
						Progress:      waited.Seconds(),
						Message:       fmt.Sprintf("still working after %s", waited.Round(time.Second)),
					})
				}
			}
		}()
		// No notification may follow the result.
		defer wg.Wait()
		defer close(done)
		return next(ctx, method, req)
	}
}
