package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"wmpfworkbench/internal/dumpclient"
)

func TestMacAccountService(t *testing.T) {
	exe := os.Getenv("WMPF_TEST_ACCOUNTS")
	if exe == "" {
		t.Skip("optional packaged account service")
	}
	d := &MacDesktop{}
	d.backend.ctx = context.Background()
	d.accounts.exe = exe
	d.accounts.home = t.TempDir()
	defer d.StopAccountService()
	if !d.HasAccountService() {
		t.Fatal("missing account component")
	}
	panel, err := d.StartAccountService()
	if err != nil || !panel.Running || panel.Online || panel.Nickname != "" || len(panel.Channels) == 0 {
		t.Fatalf("fresh account service: %v channels=%d", err, len(panel.Channels))
	}
	client := d.accounts.client
	if _, err := d.StartAccountService(); err != nil || d.accounts.client != client {
		t.Fatal("refresh replaced service", err)
	}
	t.Logf("verified authenticated local service, %d channels, empty temporary store", len(panel.Channels))
	d.StopAccountService()
	if client.Reachable(context.Background()) {
		t.Fatal("account process still listening")
	}
	if _, err := d.PollAccountQR(); err == nil {
		t.Fatal("session survived shutdown")
	}
}

func TestMacAccountQRFlow(t *testing.T) {
	for _, end := range []string{"confirmed", "expired", "cancelled"} {
		t.Run(end, func(t *testing.T) {
			states := []string{"waiting", "scanned", end}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/ilink/login/qr":
					fmt.Fprint(w, `{"ok":true,"data":{"sessionId":"local","qrImage":"data:image/png;base64,AA=="}}`)
				case "/api/ilink/login/check":
					fmt.Fprintf(w, `{"ok":true,"data":{"status":%q,"openid":"private","message":"private"}}`, states[0])
					states = states[1:]
				default:
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			d := &MacDesktop{}
			d.backend.ctx = context.Background()
			d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: server.URL})
			if image, err := d.CreateAccountQR("appstore"); err != nil || image != "data:image/png;base64,AA==" {
				t.Fatal("invalid image", err)
			}
			for _, want := range []string{"waiting", "scanned", end} {
				if got, err := d.PollAccountQR(); err != nil || got != want {
					t.Fatal(got, err)
				}
			}
			if _, err := d.PollAccountQR(); err == nil {
				t.Fatal("reused finished QR session")
			}
		})
	}
}

func TestMacAccountExpiredBeforePoll(t *testing.T) {
	d := new(MacDesktop)
	d.accounts.session = "expired"
	d.accounts.expires = time.Now().Add(-time.Second)
	if status, err := d.PollAccountQR(); status != "expired" || err != nil || d.accounts.session != "" {
		t.Fatal(status, err)
	}
}

func TestMacLoginFailure(t *testing.T) {
	const prefix = "the service refused the request: login confirmed, but exchanging it failed: "
	for _, tc := range []struct {
		code, info, want string
		retry            bool
	}{
		{"network", "private", "扫码查询网络中断，请检查网络后重新扫码", true},
		{"upstream_rejected", prefix + "the service refused the request: oauth callback 403 (-13): private", "手机已确认，渠道授权回调失败（HTTP 403，错误码 -13）", false},
		{"upstream_rejected", prefix + "the OAuth callback did not set the required cookies", "手机已确认，渠道未返回登录凭据", false},
		{"upstream_rejected", prefix + "login_buffer failed: private", "手机已确认，渠道未签发登录票据", false},
		{"upstream_rejected", prefix + "network error: private", "手机已确认，授权时网络中断，请检查网络并刷新账号状态", false},
		{"private", "private", "查询扫码状态失败，请刷新账号状态", false},
	} {
		got, retry := macLoginFailure(&dumpclient.APIError{Code: tc.code, Message: tc.info})
		if got != tc.want || retry != tc.retry {
			t.Fatal(got, retry)
		}
	}
}

func TestMacQRNetworkRetry(t *testing.T) {
	for _, recoverAt := range []int{3, 4} {
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			if n == recoverAt {
				fmt.Fprint(w, `{"ok":true,"data":{"status":"confirmed"}}`)
				return
			}
			http.Error(w, `{"ok":false,"error":{"code":"network","message":"private"}}`, 500)
		}))
		d := new(MacDesktop)
		d.backend.ctx = context.Background()
		d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: srv.URL})
		d.accounts.session = "local"
		for i := 0; i < 2; i++ {
			if s, e := d.PollAccountQR(); s != "retrying" || e != nil {
				t.Fatal(s, e)
			}
		}
		s, e := d.PollAccountQR()
		if (recoverAt == 3 && (s != "confirmed" || e != nil)) || (recoverAt == 4 && e == nil) || d.accounts.session != "" {
			t.Fatal(s, e)
		}
		srv.Close()
	}
}

func TestMacCheckAccount(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kaStatus  int
		kaBody    string
		stBody    string
		wantOnline bool
		wantNote  string
	}{
		{
			name:       "ok",
			kaStatus:   200,
			kaBody:     `{"ok":true,"data":{"account":{"online":true,"nickName":"管家","provider":"pcmgr"}}}`,
			stBody:     `{"ok":true,"data":{"account":{"online":true,"nickName":"管家","provider":"pcmgr"}}}`,
			wantOnline: true,
			wantNote:   "已完成账号保活检查",
		},
		{
			name:       "session_expired_safe_note",
			kaStatus:   400,
			kaBody:     `{"ok":false,"error":{"code":"session_expired","message":"private secret"}}`,
			stBody:     `{"ok":true,"data":{"account":{"online":false,"nickName":"管家","provider":"pcmgr"}}}`,
			wantOnline: false,
			wantNote:   "登录已失效，请重新扫码",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/ilink/account/keepalive":
					w.WriteHeader(tc.kaStatus)
					fmt.Fprint(w, tc.kaBody)
				case "/api/ilink/channels":
					fmt.Fprint(w, `{"ok":true,"data":{"channels":[{"id":"pcmgr","name":"电脑管家","available":true,"default":true}]}}`)
				case "/api/ilink/status":
					fmt.Fprint(w, tc.stBody)
				default:
					t.Errorf("unexpected path: %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			d := &MacDesktop{}
			d.backend.ctx = context.Background()
			d.accounts.client = dumpclient.New(dumpclient.Options{BaseURL: srv.URL})
			d.accounts.done = make(chan struct{})
			panel, err := d.CheckAccount()
			if err != nil {
				t.Fatal(err)
			}
			if !panel.Running || panel.Online != tc.wantOnline || panel.Note != tc.wantNote {
				t.Fatalf("panel=%+v wantOnline=%v wantNote=%q", panel, tc.wantOnline, tc.wantNote)
			}
		})
	}
}
