package dropserver

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-core/wakestream"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/buildinfo"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	controlPlaneStoreKey = "dropControlPlaneState"

	// Alert thresholds for control-plane self-observability.
	cpDiskWarnFreeRatio     = 0.15
	cpDiskCriticalFreeRatio = 0.08
	cpDiskAlertMaxFreeBytes = 5 << 30   // require both low ratio AND <5 GiB free
	cpWALWarnBytes          = 256 << 20 // 256 MiB WAL suggests checkpoint/Litestream stall
)

type controlPlaneState struct {
	mu          sync.RWMutex
	startedAt   time.Time
	livePath    string
	domain      string
	lastSyncAt  time.Time
	lastSyncMs  int64
	lastError   string
	lastErrorAt time.Time
	syncCount   int64
	errorCount  int64
}

func init() {
	register("control_plane.status", controlPlaneStatus)
}

func bindControlPlane(app core.App, livePath, domain string) {
	st := &controlPlaneState{
		startedAt: time.Now().UTC(),
		livePath:  strings.TrimSpace(livePath),
		domain:    strings.TrimSpace(domain),
	}
	app.Store().Set(controlPlaneStoreKey, st)
}

func controlPlaneStateOf(app core.App) *controlPlaneState {
	if raw, ok := app.Store().Get(controlPlaneStoreKey).(*controlPlaneState); ok && raw != nil {
		return raw
	}
	return app.Store().GetOrSet(controlPlaneStoreKey, func() any {
		return &controlPlaneState{startedAt: time.Now().UTC()}
	}).(*controlPlaneState)
}

func recordReplicaSync(app core.App, took time.Duration, err error) {
	if app == nil {
		return
	}
	st := controlPlaneStateOf(app)
	now := time.Now().UTC()
	st.mu.Lock()
	defer st.mu.Unlock()
	if err != nil {
		st.errorCount++
		st.lastError = cleanSingleLine(err.Error(), 240)
		st.lastErrorAt = now
		return
	}
	st.syncCount++
	st.lastSyncAt = now
	st.lastSyncMs = took.Milliseconds()
	st.lastError = ""
	st.lastErrorAt = time.Time{}
}

func controlPlaneStatus(c *Ctx, _ *dropapi.MeInput) (any, error) {
	return collectControlPlaneStatus(c.App), nil
}

func collectControlPlaneStatus(app core.App) dropapi.ControlPlaneStatus {
	st := controlPlaneStateOf(app)
	st.mu.RLock()
	startedAt := st.startedAt
	livePath := st.livePath
	domain := st.domain
	lastSyncAt := st.lastSyncAt
	lastSyncMs := st.lastSyncMs
	lastError := st.lastError
	lastErrorAt := st.lastErrorAt
	syncCount := st.syncCount
	errorCount := st.errorCount
	st.mu.RUnlock()

	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	uptime := int64(time.Since(startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	hostname, _ := os.Hostname()
	hostMem := readLinuxMemInfo()
	diskPath := app.DataDir()
	if livePath != "" {
		diskPath = filepath.Dir(livePath)
	}
	disk := readDiskStats(diskPath)
	dbStats := readDatabaseStats(livePath, app.DataDir())

	sseClients := 0
	if broker := app.SubscriptionsBroker(); broker != nil {
		sseClients = broker.TotalClients()
	}
	wakeSubs := 0
	if wb := wakestream.FromApp(app); wb != nil {
		wakeSubs = wb.Status().SubscribersTotal
	}

	var pushSubs, openIncidents, pendingSecrets, pendingApps int
	_ = app.DB().NewQuery("SELECT COUNT(*) FROM drop_push_subscriptions").Row(&pushSubs)
	_ = app.DB().NewQuery("SELECT COUNT(*) FROM drop_incidents WHERE status != 'resolved' AND origin = 'platform'").Row(&openIncidents)
	_ = app.DB().NewQuery("SELECT COUNT(*) FROM drop_secret_deletions").Row(&pendingSecrets)
	_ = app.DB().NewQuery("SELECT COUNT(*) FROM drop_app_deletions WHERE completed = 0").Row(&pendingApps)

	svc := servicesOf(app)
	smtpConfigured := app.Settings().SMTP.Enabled && strings.TrimSpace(app.Settings().SMTP.Host) != ""
	dnsConfigured := currentDNS(app) != nil
	polarConfigured := svc.Polar != nil
	usageConfigured := svc.Usage != nil

	replica := dropapi.ControlPlaneReplica{
		Enabled:    svc.Replica != nil,
		LastSyncMs: lastSyncMs,
		LastError:  lastError,
		SyncCount:  syncCount,
		ErrorCount: errorCount,
	}
	if !lastSyncAt.IsZero() {
		replica.LastSyncAt = lastSyncAt.UTC().Format(time.RFC3339)
	}
	if !lastErrorAt.IsZero() {
		replica.LastErrorAt = lastErrorAt.UTC().Format(time.RFC3339)
	}

	status := "healthy"
	if replica.LastError != "" || openIncidents > 0 || dbStats.WalBytes >= cpWALWarnBytes {
		status = "degraded"
	} else if disk != nil && disk.TotalBytes > 0 {
		freeRatio := float64(disk.AvailableBytes) / float64(disk.TotalBytes)
		if freeRatio < cpDiskWarnFreeRatio && disk.AvailableBytes < cpDiskAlertMaxFreeBytes {
			status = "degraded"
		}
	}

	edition := svc.Edition
	if edition == "" {
		edition = dropapi.EditionStandard
	}
	if domain == "" {
		domain = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(app.Settings().Meta.AppURL, "https://"), "http://"))
	}

	return dropapi.ControlPlaneStatus{
		Status:          status,
		Version:         buildinfo.Version,
		Commit:          buildinfo.Commit,
		Edition:         edition,
		Domain:          domain,
		Hostname:        strings.TrimSpace(hostname),
		BootID:          readLinuxBootID(),
		StartedAt:       startedAt.UTC().Format(time.RFC3339),
		UptimeSeconds:   uptime,
		GoVersion:       runtime.Version(),
		NumCPU:          runtime.NumCPU(),
		Goroutines:      runtime.NumGoroutine(),
		ProcessRSSBytes: readLinuxProcessRSS(),
		HeapAllocBytes:  int64(mem.HeapAlloc),
		LoadAvg1:        readLinuxLoadAvg1(),
		HostMemory:      hostMem,
		Disk:            disk,
		Database:        dbStats,
		Replica:         replica,
		Realtime: dropapi.ControlPlaneRealtime{
			SSEClients:      sseClients,
			WakeSubscribers: wakeSubs,
		},
		Subsystems: dropapi.ControlPlaneSubsystems{
			WebPushSubscriptions:  pushSubs,
			OpenPlatformIncidents: openIncidents,
			PendingCleanupJobs:    pendingSecrets + pendingApps,
			SMTPConfigured:        smtpConfigured,
			DNSConfigured:         dnsConfigured,
			PolarConfigured:       polarConfigured,
			UsageConfigured:       usageConfigured,
		},
	}
}

func scanControlPlaneIncidents(app core.App) {
	st := controlPlaneStateOf(app)
	st.mu.RLock()
	livePath := st.livePath
	st.mu.RUnlock()

	diskPath := app.DataDir()
	if livePath != "" {
		diskPath = filepath.Dir(livePath)
	}
	if disk := readDiskStats(diskPath); disk != nil && disk.TotalBytes > 0 {
		freeRatio := float64(disk.AvailableBytes) / float64(disk.TotalBytes)
		if freeRatio < cpDiskWarnFreeRatio && disk.AvailableBytes < cpDiskAlertMaxFreeBytes {
			sev := dropapi.IncidentSeverityWarning
			if freeRatio < cpDiskCriticalFreeRatio {
				sev = dropapi.IncidentSeverityCritical
			}
			freePct := int(freeRatio * 100)
			recordIncident(app, incidentInput{
				DedupKey: "control_plane_disk_low",
				Kind:     "control_plane_disk_low",
				Severity: sev,
				Summary:  fmt.Sprintf("Control-plane disk is low: %d MiB free (%d%% available)", disk.AvailableBytes>>20, freePct),
				Detail: map[string]any{
					"available_bytes": disk.AvailableBytes,
					"total_bytes":     disk.TotalBytes,
					"free_percent":    freePct,
				},
			})
		} else {
			resolveIncidentByKey(app, "control_plane_disk_low", "system")
		}
	}

	dbStats := readDatabaseStats(livePath, app.DataDir())
	if dbStats.WalBytes >= cpWALWarnBytes {
		recordIncident(app, incidentInput{
			DedupKey: "control_plane_wal_large",
			Kind:     "control_plane_wal_large",
			Severity: dropapi.IncidentSeverityWarning,
			Summary:  fmt.Sprintf("Control-plane SQLite WAL is %d MiB — check Litestream or stuck readers", dbStats.WalBytes>>20),
			Detail: map[string]any{
				"wal_bytes":  dbStats.WalBytes,
				"main_bytes": dbStats.MainBytes,
			},
		})
	} else {
		resolveIncidentByKey(app, "control_plane_wal_large", "system")
	}
}

func readDatabaseStats(livePath, dataDir string) dropapi.ControlPlaneDatabase {
	path := strings.TrimSpace(livePath)
	if path == "" && dataDir != "" {
		path = filepath.Join(dataDir, "data.db")
	}
	if path == "" {
		return dropapi.ControlPlaneDatabase{}
	}
	fileSize := func(p string) int64 {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			return 0
		}
		return info.Size()
	}
	return dropapi.ControlPlaneDatabase{
		MainBytes: fileSize(path),
		WalBytes:  fileSize(path + "-wal"),
		ShmBytes:  fileSize(path + "-shm"),
	}
}

func readDiskStats(dir string) *dropapi.ControlPlaneDisk {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil || st.Blocks == 0 || st.Bsize <= 0 {
		return nil
	}
	bsize := uint64(st.Bsize)
	return &dropapi.ControlPlaneDisk{
		TotalBytes:     int64(st.Blocks * bsize),
		AvailableBytes: int64(st.Bavail * bsize),
	}
}

func readLinuxBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readLinuxLoadAvg1() *float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return nil
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return nil
	}
	return &v
}

func readLinuxProcessRSS() int64 {
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || pages <= 0 {
		return 0
	}
	return pages * int64(os.Getpagesize())
}

func readLinuxMemInfo() *dropapi.ControlPlaneMemory {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil
	}
	defer f.Close()

	var totalKiB, availKiB int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			totalKiB = parseProcKiB(line)
		case strings.HasPrefix(line, "MemAvailable:"):
			availKiB = parseProcKiB(line)
		}
		if totalKiB > 0 && availKiB > 0 {
			break
		}
	}
	if totalKiB <= 0 {
		return nil
	}
	return &dropapi.ControlPlaneMemory{
		TotalBytes:     totalKiB * 1024,
		AvailableBytes: availKiB * 1024,
	}
}

func parseProcKiB(line string) int64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}
