package daemon

import (
	"context"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// helloPartWait is how long Hello waits for a part a device can do without. Hello is the apps' heartbeat (10 s
// timeout per beat; two consecutive timeouts drop the host).
const helloPartWait = 2 * time.Second

// helloPart is a part of Hello's answer that may be slow (a GPU tool, a folder on a slow disk) or stuck: past
// helloPartWait Hello goes out with the part's last answer. The brief reads its slow parts the same way (brief_parts.go).
type helloPart[T any] struct {
	mu   sync.Mutex
	last T
	late int // reads that ran past their wait and have not ended
}

// get reads the part, or gives its last answer (empty before the first) when the read runs past wait; who is the call
// that goes on without it. While a late read still
// runs it starts no other, so a stuck part costs one goroutine and later calls do not wait.
func (p *helloPart[T]) get(d *Daemon, who, name string, wait time.Duration, read func(context.Context) T) T {
	p.mu.Lock()
	if p.late > 0 {
		defer p.mu.Unlock()
		return p.last
	}
	p.mu.Unlock()
	done, ended, overdue := make(chan struct{}), false, false // ended and overdue are under mu
	started := d.goBG(func() {
		ctx, cancel := d.stopCtx() // not the request's: a read cut short would be kept as the last answer
		defer cancel()
		v := read(ctx)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.last, ended = v, true
		if overdue {
			p.late--
		}
		close(done)
	})
	if started {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if started && !ended {
		overdue = true
		p.late++
		d.log.Warn(who+" answers without a slow part: its last reading is sent", "part", name)
	}
	return p.last
}

type helloCLIInfo struct {
	installed []string
	info      []*v1.CliInfo
	noGit     bool
}

// helloParts reads Hello's slow parts side by side: the CLIs of this host and, with engines set, its local engines.
func (d *Daemon) helloParts(engines bool) (clis helloCLIInfo, local []*v1.LocalEngine) {
	var wg sync.WaitGroup
	if engines {
		wg.Go(func() { local = d.helloEngines.get(d, "Hello", "local engines", helloPartWait, d.localEnginesInfoAll) })
	}
	clis = d.helloCLIs.get(d, "Hello", "CLIs", helloPartWait, func(context.Context) helloCLIInfo {
		return helloCLIInfo{installed: d.installedCLIs(), info: d.cliInfo(), noGit: !d.hasGit()}
	})
	wg.Wait()
	return clis, local
}
