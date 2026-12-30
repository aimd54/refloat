// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type Publisher interface {
	Publish(event string, data any)
}

type Service struct {
	st     *store.Store
	box    *secret.Box
	mapper *mapping.Mapper
	scorer *score.Computer
	bus    Publisher
	log    *slog.Logger
	client *http.Client
}

func New(st *store.Store, box *secret.Box, mapper *mapping.Mapper, scorer *score.Computer, bus Publisher, log *slog.Logger) *Service {
	return &Service{
		st: st, box: box, mapper: mapper, scorer: scorer, bus: bus, log: log,
		client: &http.Client{Timeout: 20 * time.Second},
	}
}

// Schedule is stored under settings key "notify.schedule".
type Schedule struct {
	RPOCron    string `json:"rpo_cron,omitempty"`    // default: daily 08:00
	DigestCron string `json:"digest_cron,omitempty"` // default: Monday 09:00
}

func (s Schedule) withDefaults() Schedule {
	if s.RPOCron == "" {
		s.RPOCron = "0 8 * * *"
	}
	if s.DigestCron == "" {
		s.DigestCron = "0 9 * * 1"
	}
	return s
}

// Start runs the daily RPO-breach check and the weekly digest until ctx
// is done. Delivery failures are logged, never fatal.
func (s *Service) Start(ctx context.Context) {
	var sched Schedule
	if _, err := s.st.GetSetting("notify.schedule", &sched); err != nil {
		s.log.Error("load notify schedule", "err", err)
	}
	sched = sched.withDefaults()

	c := cron.New()
	if _, err := c.AddFunc(sched.RPOCron, func() { s.CheckRPOBreaches(ctx, time.Now()) }); err != nil {
		s.log.Error("invalid rpo_cron; breach checks disabled", "expr", sched.RPOCron, "err", err)
	}
	if _, err := c.AddFunc(sched.DigestCron, func() { s.SendWeeklyDigest(ctx, time.Now()) }); err != nil {
		s.log.Error("invalid digest_cron; digest disabled", "expr", sched.DigestCron, "err", err)
	}
	c.Start()
	<-ctx.Done()
	<-c.Stop().Done()
}

// config returns the ntfy target and token; ok is false when ntfy is
// not configured (a valid state, notifications are opt-in).
func (s *Service) config() (NtfyConfig, string, bool) {
	var cfg NtfyConfig
	if _, err := s.st.GetSetting("notify.ntfy", &cfg); err != nil {
		s.log.Error("load ntfy config", "err", err)
		return cfg, "", false
	}
	if cfg.URL == "" || cfg.Topic == "" {
		return cfg, "", false
	}
	var token string
	if ct, ok, err := s.st.Secret(TokenSecretKey); err == nil && ok {
		if raw, err := s.box.Decrypt(ct); err == nil {
			token = string(raw)
		} else {
			s.log.Error("decrypt ntfy token", "err", err)
		}
	}
	return cfg, token, true
}

// send delivers one message and records the attempt in the
// notifications log. Unconfigured ntfy is a silent no-op.
func (s *Service) send(ctx context.Context, kind string, m Message) {
	cfg, token, ok := s.config()
	if !ok {
		s.log.Debug("ntfy not configured; dropping notification", "kind", kind)
		return
	}
	payload, _ := json.Marshal(m)
	err := sendNtfy(ctx, s.client, cfg, token, m)
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
		s.log.Error("ntfy delivery failed", "kind", kind, "err", err)
	}
	if logErr := s.st.LogNotification(kind, payload, err == nil, errMsg); logErr != nil {
		s.log.Error("log notification", "err", logErr)
	}
	if s.bus != nil {
		s.bus.Publish("notification.sent", map[string]any{"kind": kind, "delivered": err == nil})
	}
}

// SendTest lets the settings UI verify the ntfy configuration.
func (s *Service) SendTest(ctx context.Context) error {
	cfg, token, ok := s.config()
	if !ok {
		return fmt.Errorf("ntfy is not configured (set notify.ntfy url and topic)")
	}
	m := Message{Title: "Refloat test", Body: "ntfy delivery works.", Tags: []string{"white_check_mark"}}
	err := sendNtfy(ctx, s.client, cfg, token, m)
	payload, _ := json.Marshal(m)
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	_ = s.st.LogNotification("test", payload, err == nil, errMsg)
	return err
}

// DrillFinished implements drill.Notifier. Passes are silence, only
// failures interrupt someone's day.
func (s *Service) DrillFinished(run store.DrillRun, d store.Drill, svc store.Service) {
	if run.Status == "passed" {
		return
	}
	body := fmt.Sprintf("Failure: %s", run.FailureKind)
	if run.Summary != "" {
		body += "\n" + run.Summary
	}
	body += fmt.Sprintf("\nRun %s; see the evidence transcript in Refloat.", shortID(run.ID))
	s.send(context.Background(), "drill_failed", Message{
		Title:    fmt.Sprintf("Drill failed: %s L%d", svc.Name, d.Level),
		Body:     body,
		Priority: "high",
		Tags:     []string{"rotating_light"},
	})
}

// CheckRPOBreaches sends one aggregated message listing services whose
// newest covering backup is older than their policy. No breaches means
// no message, and an unchanged breach list is not re-sent.
func (s *Service) CheckRPOBreaches(ctx context.Context, now time.Time) {
	rpos, err := s.mapper.RPOForServices(now)
	if err != nil {
		s.log.Error("rpo check", "err", err)
		return
	}
	services, err := s.st.ListServices()
	if err != nil {
		s.log.Error("rpo check", "err", err)
		return
	}

	var lines []string
	for _, svc := range services {
		rpo := rpos[svc.ID]
		if !rpo.Mapped || !rpo.Breach {
			continue
		}
		if rpo.MeasuredSeconds != nil {
			lines = append(lines, fmt.Sprintf("%s: newest backup %s old (policy %s)",
				svc.Name, humanDur(*rpo.MeasuredSeconds), humanDur(rpo.PolicySeconds)))
		} else {
			lines = append(lines, svc.Name+": mapped, but no covering snapshot found")
		}
	}
	if len(lines) == 0 {
		return
	}
	sort.Strings(lines)
	body := strings.Join(lines, "\n")

	// Same breach list as last time → stay quiet.
	if last, err := s.st.LastNotification("rpo_breach"); err == nil && last != nil {
		var prev Message
		if json.Unmarshal(last.Payload, &prev) == nil && prev.Body == body {
			s.log.Debug("rpo breach list unchanged; suppressing repeat")
			return
		}
	}

	s.send(ctx, "rpo_breach", Message{
		Title:    fmt.Sprintf("RPO breach: %d service(s)", len(lines)),
		Body:     body,
		Priority: "high",
		Tags:     []string{"warning"},
	})
}

// SendWeeklyDigest is the calm heartbeat (design P1): factual numbers,
// sent even when, especially when, everything is green.
func (s *Service) SendWeeklyDigest(ctx context.Context, now time.Time) {
	services, err := s.st.ListServices()
	if err != nil {
		s.log.Error("digest", "err", err)
		return
	}
	rpos, err := s.mapper.RPOForServices(now)
	if err != nil {
		s.log.Error("digest", "err", err)
		return
	}

	verified, breaches := 0, 0
	results := map[string]score.Result{}
	var restoreLines []string
	for _, svc := range services {
		res, err := s.scorer.ForService(svc, rpos[svc.ID], now)
		if err != nil {
			s.log.Error("digest score", "service", svc.Name, "err", err)
			continue
		}
		results[svc.ID] = res
		if rpos[svc.ID].Breach {
			breaches++
		}
		passes, err := s.st.LatestPassedRuns(svc.ID)
		if err != nil {
			continue
		}
		recent := false
		for level, run := range passes {
			if level < 1 || run.FinishedAt == nil {
				continue
			}
			if t, err := time.Parse(time.RFC3339Nano, *run.FinishedAt); err == nil && now.Sub(t) < 30*24*time.Hour {
				recent = true
			}
			// Highlight measured restore times from the deepest levels.
			if level >= 2 && run.RTOms != nil {
				restoreLines = append(restoreLines, fmt.Sprintf("%s restores in %s (L%d)",
					svc.Name, (time.Duration(*run.RTOms)*time.Millisecond).Round(time.Second), level))
			}
		}
		if recent {
			verified++
		}
	}
	labScore := s.scorer.LabScore(results, services)

	since := store.FormatTime(now.Add(-7 * 24 * time.Hour))
	runs, err := s.st.ListDrillRuns(store.DrillRunFilter{Since: since, Limit: 1000})
	if err != nil {
		s.log.Error("digest runs", "err", err)
		return
	}
	passed, failed := 0, 0
	for _, r := range runs {
		switch r.Status {
		case "passed":
			passed++
		case "failed":
			failed++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Lab score %d/100.\n", labScore)
	fmt.Fprintf(&b, "%d services documented, %d verified by a drill in the last 30 days.\n", len(services), verified)
	fmt.Fprintf(&b, "This week: %d drills, %d passed, %d failed.\n", passed+failed, passed, failed)
	if breaches > 0 {
		fmt.Fprintf(&b, "RPO breaches: %d; see the RPO report.\n", breaches)
	} else {
		b.WriteString("RPO: all mapped services within policy.\n")
	}
	sort.Strings(restoreLines)
	for _, l := range restoreLines {
		b.WriteString(l)
		b.WriteByte('\n')
	}

	tag := "white_check_mark"
	if failed > 0 || breaches > 0 {
		tag = "warning"
	}
	s.send(ctx, "weekly_digest", Message{
		Title: "Refloat weekly digest",
		Body:  strings.TrimRight(b.String(), "\n"),
		Tags:  []string{tag},
	})
}

func humanDur(seconds int64) string {
	return (time.Duration(seconds) * time.Second).Round(time.Second).String()
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
