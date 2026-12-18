package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestWebhookBearerToken(t *testing.T) {
	const payload = `{"version":"4","status":"firing","alerts":[{"status":"firing"}]}`
	for _, tc := range []struct {
		name, auth, query string
		status            int
	}{
		{name: "bearer header", auth: "Bearer secret", status: http.StatusOK},
		{name: "lowercase scheme", auth: "bearer secret", status: http.StatusOK},
		{name: "query parameter", query: "secret", status: http.StatusOK},
		{name: "wrong bearer", auth: "Bearer wrong", status: http.StatusBadRequest},
		{name: "header wins over query", auth: "Bearer wrong", query: "secret", status: http.StatusBadRequest},
		{name: "other scheme ignored", auth: "Basic secret", status: http.StatusBadRequest},
		{name: "empty bearer", auth: "Bearer ", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &plugintest.API{}
			api.On("LogInfo", mock.Anything).Maybe()
			api.On("CreatePost", mock.Anything).Return(&model.Post{}, (*model.AppError)(nil)).Maybe()
			p := &Plugin{BotUserID: "bot", AlertConfigIDChannelID: map[string]string{"0": "channel"}}
			p.SetAPI(api)
			p.setConfiguration(&configuration{AlertConfigs: map[string]alertConfig{"0": {ID: "0", Token: "secret"}}})

			target := "/api/webhook"
			if tc.query != "" {
				target += "?token=" + tc.query
			}
			r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(payload))
			if tc.auth != "" {
				r.Header.Set("Authorization", tc.auth)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(nil, w, r)
			require.Equal(t, tc.status, w.Code)
		})
	}
}

// alertsServer serves one firing alert and counts requests.
func alertsServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	now := time.Now().UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`[{"labels":{"alertname":"test"},"startsAt":"` + now + `"}]`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestCommandsOnlyUseAccessibleConfigs(t *testing.T) {
	east, eastCalls := alertsServer(t)
	west, westCalls := alertsServer(t)

	api := &plugintest.API{}
	mockAccess(api, "user", "east-channel", accessMember)
	mockAccess(api, "user", "west-channel", accessNone)
	api.On("CreatePost", mock.MatchedBy(func(post *model.Post) bool {
		return post.ChannelId == "east-channel"
	})).Return(&model.Post{}, (*model.AppError)(nil)).Once()

	p := &Plugin{BotUserID: "bot", AlertConfigIDChannelID: map[string]string{"east": "east-channel", "west": "west-channel"}}
	p.SetAPI(api)
	p.setConfiguration(&configuration{AlertConfigs: map[string]alertConfig{
		"east": {ID: "east", AlertManagerURL: east.URL},
		"west": {ID: "west", AlertManagerURL: west.URL},
	}})

	msg, err := p.handleAlert(&model.CommandArgs{UserId: "user", ChannelId: "elsewhere"})
	require.NoError(t, err)
	require.Empty(t, msg)
	require.EqualValues(t, 1, eastCalls.Load())
	require.Zero(t, westCalls.Load(), "an inaccessible config's Alertmanager must not be queried")
	api.AssertExpectations(t)
}

func TestCommandsWithoutAccess(t *testing.T) {
	am, calls := alertsServer(t)
	api := &plugintest.API{}
	mockAccess(api, "user", "channel", accessNone)
	p := &Plugin{BotUserID: "bot", AlertConfigIDChannelID: map[string]string{"0": "channel"}}
	p.SetAPI(api)
	p.setConfiguration(&configuration{AlertConfigs: map[string]alertConfig{"0": {ID: "0", AlertManagerURL: am.URL}}})

	args := &model.CommandArgs{UserId: "user"}
	for name, handler := range map[string]func(*model.CommandArgs) (string, error){
		"alerts":   p.handleAlert,
		"status":   p.handleStatus,
		"silences": p.handleListSilences,
	} {
		t.Run(name, func(t *testing.T) {
			msg, err := handler(args)
			require.NoError(t, err)
			require.Equal(t, noAccessibleConfigsMsg, msg)
		})
	}
	require.Zero(t, calls.Load())
	api.AssertNotCalled(t, "CreatePost", mock.Anything)
}

func TestCommandsWithoutConfigs(t *testing.T) {
	p := &Plugin{}
	p.SetAPI(&plugintest.API{})
	p.setConfiguration(&configuration{AlertConfigs: map[string]alertConfig{}})
	msg, err := p.handleStatus(&model.CommandArgs{UserId: "user"})
	require.NoError(t, err)
	require.Equal(t, "No alert managers are configured!", msg)
}

func TestNewCommandPostThread(t *testing.T) {
	p := &Plugin{BotUserID: "bot", AlertConfigIDChannelID: map[string]string{"0": "alerts"}}

	same := p.newCommandPost(&model.CommandArgs{ChannelId: "alerts", RootId: "thread"}, "0")
	require.Equal(t, "alerts", same.ChannelId)
	require.Equal(t, "thread", same.RootId)

	other := p.newCommandPost(&model.CommandArgs{ChannelId: "elsewhere", RootId: "thread"}, "0")
	require.Equal(t, "alerts", other.ChannelId)
	require.Empty(t, other.RootId, "a thread from another channel must not be reused")
}
