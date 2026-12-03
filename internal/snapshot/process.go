package snapshot

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
)

// chromedp attaches to our pipe transport. Closing the context reaps the
// process and removes its private profile, including on startup failure.
type pipeAllocator struct {
	path, proxy string
	mhtmlLimit  int
	pipe        *boundedPipe
	wg          sync.WaitGroup
}

func (a *pipeAllocator) Attaches() bool { return true }
func (a *pipeAllocator) Wait()          { a.wg.Wait() }
func (a *pipeAllocator) Allocate(ctx context.Context, opts ...chromedp.BrowserOption) (*chromedp.Browser, error) {
	profile, err := os.MkdirTemp("", "bookmark-chromium-")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, a.path,
		"--headless", "--hide-scrollbars", "--mute-audio", "--no-first-run", "--no-default-browser-check",
		"--disable-background-networking", "--enable-features=NetworkService,NetworkServiceInProcess",
		"--disable-background-timer-throttling", "--disable-backgrounding-occluded-windows",
		"--disable-breakpad", "--disable-client-side-phishing-detection", "--disable-default-apps",
		"--disable-dev-shm-usage", "--disable-extensions", "--disable-features=Translate,BlinkGenPropertyTrees",
		"--disable-hang-monitor", "--disable-ipc-flooding-protection", "--disable-prompt-on-repost",
		"--disable-renderer-backgrounding", "--disable-sync", "--force-color-profile=srgb",
		"--metrics-recording-only", "--safebrowsing-disable-auto-update", "--enable-automation",
		"--password-store=basic", "--use-mock-keychain",
		"--disable-quic", "--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--proxy-bypass-list=<-loopback>", "--proxy-server="+a.proxy, "--user-data-dir="+profile,
		"--remote-debugging-pipe", "about:blank")

	pipe, err := startPipe(cmd)
	if err != nil {
		os.RemoveAll(profile)
		return nil, err
	}
	pipe.mhtmlLimit = a.mhtmlLimit
	a.pipe = pipe
	a.wg.Go(func() {
		cmd.Wait()
		os.RemoveAll(profile)
	})
	return chromedp.NewBrowserTransport(ctx, pipe, opts...)
}

func startPipe(cmd *exec.Cmd) (*boundedPipe, error) {
	childIn, commands, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	responses, childOut, err := os.Pipe()
	if err != nil {
		commands.Close()
		return nil, err
	}
	defer childOut.Close()
	pipe := newBoundedPipe(responses, commands)
	// EOF on the control pipe lets Chrome shut its children down before profile cleanup.
	cmd.Cancel = pipe.Close
	cmd.WaitDelay = 2 * time.Second
	if err = attachPipes(cmd, childIn, childOut, commands, responses); err == nil {
		err = cmd.Start()
	}
	if err != nil {
		pipe.Close()
		return nil, err
	}
	return pipe, nil
}
