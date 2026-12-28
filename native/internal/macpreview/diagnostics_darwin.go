package macpreview

import (
	"slices"
	"time"
)

// Keep a single in-memory report. Never store the session, paths, project
// data, raw host output, user identifiers or compiler errors here.
type StageTiming struct {
	Stage   string `json:"stage"`
	Elapsed int64  `json:"elapsed_ms"`
}
type Report struct {
	Engine           string        `json:"engine,omitempty"`
	Fallback         string        `json:"fallback,omitempty"`
	State            string        `json:"state"`
	Failure          string        `json:"failure,omitempty"`
	Stages           []StageTiming `json:"stages"`
	HostArchitecture string        `json:"host_architecture,omitempty"`
	XWeb             int32         `json:"xweb_version,omitempty"`
	PublicLib        int32         `json:"public_lib_version,omitempty"`
	ManagerV3        bool          `json:"applet_manager_v3"`
	Login            string        `json:"sandbox_status,omitempty"`
	SampleLaunch     string        `json:"sample_launch_code,omitempty"`
	Embedded         bool          `json:"embedded"`
	Width            int           `json:"width,omitempty"`
	Height           int           `json:"height,omitempty"`
}

func (m *Manager) Diagnostics() Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.report
	d.Stages = slices.Clone(d.Stages)
	if d.State == "" {
		d.State = "idle"
	}
	if m.state.Running {
		m.snapshot(&d)
	}
	return d
}

// All methods below run under m.mu.
func (m *Manager) snapshot(d *Report) {
	s := m.state
	d.Engine, d.Fallback = s.Engine, s.Fallback
	d.HostArchitecture = s.HostArchitecture
	d.ManagerV3 = s.AppletManagerV3
	d.Login = m.login
	d.SampleLaunch = s.SampleLaunchCode
	d.Embedded = s.Ready && s.WidgetID != ""
	d.Width, d.Height = s.Width, s.Height
}
func (m *Manager) beginReport() {
	m.startTime = time.Now()
	m.report = Report{State: "starting", Stages: []StageTiming{}}
}
func (m *Manager) recordStage(code string) {
	if m.startTime.IsZero() || len(m.report.Stages) >= 48 {
		return
	}
	m.report.Stages = append(m.report.Stages, StageTiming{code, time.Since(m.startTime).Milliseconds()})
}
func (m *Manager) finishReport(failed bool) {
	m.snapshot(&m.report)
	m.report.State = "stopped"
	if failed {
		m.report.State = "failed"
		if m.report.Failure == "" && len(m.report.Stages) > 0 {
			m.report.Failure = m.report.Stages[len(m.report.Stages)-1].Stage
		}
	}
	m.recordStage(m.report.State)
}
