package crawler

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golang/glog"
)

var terminalProgressLock sync.Mutex

type crawlProgress struct {
	totalPages int64
	started    time.Time
	active     atomic.Int64
	completed  atomic.Int64
	failed     atomic.Int64
	bundles    atomic.Int64
	bundleDone atomic.Int64
	maps       atomic.Int64
	mapDone    atomic.Int64
	waiting    atomic.Int64
	publishing atomic.Int64
	pages      []pageProgress
	shared     *sharedAssetFetches
	stop       chan struct{}
	done       chan struct{}
}

type pageProgress struct {
	stage      atomic.Int64
	bundles    atomic.Int64
	bundleDone atomic.Int64
	maps       atomic.Int64
	mapDone    atomic.Int64
}

func (p *pageProgress) percent() int64 {
	switch p.stage.Load() {
	case 1:
		return 10 + workFraction(p.bundleDone.Load(), p.bundles.Load(), 45)
	case 2:
		return 55 + workFraction(p.mapDone.Load(), p.maps.Load(), 25)
	case 3:
		return 80
	case 4:
		return 100
	default:
		return 0
	}
}

func workFraction(done, total, weight int64) int64 {
	if total == 0 {
		return weight
	}
	return min(weight, done*weight/total)
}

func startCrawlProgress(total int, shared *sharedAssetFetches) *crawlProgress {
	if term := os.Getenv("TERM"); term == "" || term == "dumb" {
		return nil
	}
	width, height, err := terminalSize(os.Stderr)
	if err != nil || width < 20 || height < 3 {
		return nil
	}
	if !terminalProgressLock.TryLock() {
		return nil
	}
	p := &crawlProgress{
		totalPages: int64(total), started: time.Now(), shared: shared, pages: make([]pageProgress, total),
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	if err := p.reserve(height); err != nil {
		if restoreErr := restoreTerminal(); restoreErr != nil {
			glog.Warningf("Could not restore terminal after progress display: %v", restoreErr)
		}
		terminalProgressLock.Unlock()
		glog.Warningf("Could not start terminal progress display: %v", err)
		return nil
	}
	go p.renderLoop(width, height)
	return p
}

func (p *crawlProgress) reserve(height int) error {
	_, err := fmt.Fprintf(os.Stderr, "\x1b[1;%dr\x1b[%d;1H", height-1, height-1)
	return err
}

func (p *crawlProgress) renderLoop(width, height int) {
	defer close(p.done)
	defer func() {
		if err := restoreTerminal(); err != nil {
			glog.Warningf("Could not restore terminal after progress display: %v", err)
		}
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	displaying := true
	for {
		if displaying {
			if err := p.render(width, height); err != nil {
				glog.Warningf("Could not update terminal progress display: %v", err)
				return
			}
		}
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			newWidth, newHeight, err := terminalSize(os.Stderr)
			if err != nil {
				glog.Warningf("Could not read terminal size for progress display: %v", err)
				return
			}
			if newWidth < 20 || newHeight < 3 {
				if displaying {
					if err := restoreTerminal(); err != nil {
						glog.Warningf("Could not restore terminal after progress display: %v", err)
						return
					}
					displaying = false
				}
				continue
			}
			if !displaying || newHeight != height {
				if err := p.reserve(newHeight); err != nil {
					glog.Warningf("Could not resize terminal progress display: %v", err)
					return
				}
			}
			width, height = newWidth, newHeight
			displaying = true
		}
	}
}

func (p *crawlProgress) render(width, height int) error {
	p.shared.mu.Lock()
	fetches, inflight := p.shared.fetches, len(p.shared.inflight)
	hits, joins := p.shared.cacheHits, p.shared.joined
	readBytes := p.shared.readBytes
	p.shared.mu.Unlock()
	var percent int64
	for i := range p.pages {
		percent += p.pages[i].percent()
	}
	if p.totalPages > 0 {
		percent /= p.totalPages
	}
	line := progressLine(width, percent, p.totalPages, p.completed.Load(), p.failed.Load(), p.active.Load(),
		p.bundleDone.Load(), p.bundles.Load(), p.mapDone.Load(), p.maps.Load(),
		p.waiting.Load(), p.publishing.Load(), fetches, inflight, hits, joins, readBytes, formatProgressMemory(p.shared), time.Since(p.started))
	_, err := fmt.Fprintf(os.Stderr, "\x1b7\x1b[%d;1H\x1b[2K%s\x1b8", height, line)
	return err
}

func progressLine(width int, percent, total, completed, failed, active, bundleDone, bundles, mapDone, maps, waiting, publishing int64, fetches, inflight, hits, joins int, readBytes int64, memory string, elapsed time.Duration) string {
	percent = max(0, min(100, percent))
	const barWidth = 10
	filled := int(percent) * barWidth / 100
	line := fmt.Sprintf("[%s%s] ~%d%% pages %d/%d active %d fail %d | wait %d publish %d | bundles %d/%d maps %d/%d | fetch %d active %d cache %d+%d read %s | mem %s | %s",
		strings.Repeat("#", filled), strings.Repeat("-", barWidth-filled), percent, completed, total, active, failed,
		waiting, publishing, bundleDone, bundles, mapDone, maps, fetches, inflight, hits, joins, formatBytes(readBytes), memory, elapsed.Truncate(time.Second))
	if width <= 1 {
		return ""
	}
	if len(line) >= width {
		line = fmt.Sprintf("[%s%s] ~%d%% %d/%d mem %s a%d w%d p%d B%d/%d M%d/%d",
			strings.Repeat("#", filled), strings.Repeat("-", barWidth-filled), percent, completed, total,
			memory, active, waiting, publishing, bundleDone, bundles, mapDone, maps)
	}
	if len(line) >= width {
		line = fmt.Sprintf("%d%% %s", percent, memory)
		if len(line) >= width {
			line = line[:width-1]
		}
	}
	return line
}

func (p *crawlProgress) close() {
	if p == nil {
		return
	}
	close(p.stop)
	<-p.done
	terminalProgressLock.Unlock()
}

func restoreTerminal() error {
	_, err := fmt.Fprint(os.Stderr, "\x1b7\x1b[999;1H\x1b[2K\x1b[r\x1b8")
	return err
}
