package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/cpanato/mattermost-plugin-alertmanager/server/alertmanager"
)

// fakeAlertmanager counts silence expirations.
func fakeAlertmanager(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v2/silence/") {
			calls.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

type access int

const (
	accessNone access = iota
	accessMember
	accessAdmin
)

// mockAccess sets up the permission lookups canAccessAlertConfig makes.
func mockAccess(api *plugintest.API, userID, channelID string, a access) {
	api.On("HasPermissionTo", userID, model.PermissionManageSystem).Return(a == accessAdmin).Maybe()
	if a == accessMember {
		api.On("GetChannelMember", channelID, userID).Return(&model.ChannelMember{ChannelId: channelID, UserId: userID}, (*model.AppError)(nil)).Maybe()
	} else {
		api.On("GetChannelMember", channelID, userID).Return((*model.ChannelMember)(nil), &model.AppError{Message: "not found"}).Maybe()
	}
}

func newExpirePlugin(api *plugintest.API, amURL string) *Plugin {
	p := &Plugin{BotUserID: "bot", AlertConfigIDChannelID: map[string]string{"0": "alerts"}}
	p.SetAPI(api)
	p.setConfiguration(&configuration{AlertConfigs: map[string]alertConfig{
		"0": {ID: "0", Token: "secret", AlertManagerURL: amURL},
	}})
	return p
}

func expireRequest(userID, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/expire", strings.NewReader(body))
	if userID != "" {
		r.Header.Set("Mattermost-User-Id", userID)
	}
	return r
}

func ephemeralText(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp["ephemeral_text"]
}

func TestExpireAction(t *testing.T) {
	const validBody = `{"post_id":"other-post","context":{"action":"expire","silence_id":"sil-1","config_id":"0"}}`

	for _, tc := range []struct {
		name      string
		userID    string
		body      string
		access    access
		want      string
		wantCalls int32
	}{
		{name: "no user header", body: validBody, want: staleExpireButtonMsg},
		{name: "missing config id", userID: "user", body: `{"context":{"silence_id":"sil-1"}}`, want: staleExpireButtonMsg},
		{name: "unknown config", userID: "user", body: `{"context":{"silence_id":"sil-1","config_id":"nope"}}`, want: "Alert configuration nope not found"},
		{name: "not a channel member", userID: "user", body: validBody, access: accessNone, want: permissionDeniedMsg},
		{name: "channel member", userID: "user", body: validBody, access: accessMember, want: "Silence sil-1 expired.", wantCalls: 1},
		{name: "system admin", userID: "user", body: validBody, access: accessAdmin, want: "Silence sil-1 expired.", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			am, calls := fakeAlertmanager(t)
			api := &plugintest.API{}
			api.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			api.On("LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			mockAccess(api, tc.userID, "alerts", tc.access)
			// A post from someone else must never be rewritten.
			api.On("GetPost", "other-post").Return(&model.Post{Id: "other-post", UserId: "someone", ChannelId: "alerts"}, (*model.AppError)(nil)).Maybe()

			p := newExpirePlugin(api, am.URL)
			w := httptest.NewRecorder()
			p.ServeHTTP(nil, w, expireRequest(tc.userID, tc.body))

			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, tc.want, ephemeralText(t, w))
			require.Equal(t, tc.wantCalls, calls.Load())
			api.AssertNotCalled(t, "UpdatePost", mock.Anything)
		})
	}
}

func TestExpireActionIgnoresWebhookToken(t *testing.T) {
	am, calls := fakeAlertmanager(t)
	api := &plugintest.API{}
	p := newExpirePlugin(api, am.URL)

	// Old buttons carry ?token= and arrive without the user header.
	r := httptest.NewRequest(http.MethodPost, "/api/expire?token=secret",
		strings.NewReader(`{"context":{"action":"expire","silence_id":"sil-1"}}`))
	w := httptest.NewRecorder()
	p.ServeHTTP(nil, w, r)

	require.Equal(t, staleExpireButtonMsg, ephemeralText(t, w))
	require.Zero(t, calls.Load())
}

func TestExpireActionUpdatesOwnPost(t *testing.T) {
	am, calls := fakeAlertmanager(t)
	api := &plugintest.API{}
	api.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	mockAccess(api, "user", "alerts", accessMember)

	silence := alertmanager.Silence{}
	silence.ID = "sil-1"
	silence.Status.State = "active"
	post := &model.Post{Id: "post", UserId: "bot", ChannelId: "alerts"}
	model.ParseMessageAttachment(post, []*model.MessageAttachment{ConvertSilenceToMessageAttachment(silence, alertConfig{ID: "0"})})

	api.On("GetPost", "post").Return(post, (*model.AppError)(nil))
	api.On("GetUser", "user").Return(&model.User{Id: "user", Username: "alice"}, (*model.AppError)(nil))
	api.On("UpdatePost", mock.MatchedBy(func(updated *model.Post) bool {
		attachments := updated.Attachments()
		if updated.Id != "post" || len(attachments) != 1 || attachments[0].Actions != nil {
			return false
		}
		last := attachments[0].Fields[len(attachments[0].Fields)-1]
		return last.Value == "Silence expired by alice"
	})).Return(&model.Post{}, (*model.AppError)(nil)).Once()

	p := newExpirePlugin(api, am.URL)
	w := httptest.NewRecorder()
	p.ServeHTTP(nil, w, expireRequest("user", `{"post_id":"post","context":{"action":"expire","silence_id":"sil-1","config_id":"0"}}`))

	require.Equal(t, "Silence sil-1 expired.", ephemeralText(t, w))
	require.EqualValues(t, 1, calls.Load())
	api.AssertExpectations(t)
}

func TestSilenceButtonDoesNotCarryToken(t *testing.T) {
	silence := alertmanager.Silence{}
	silence.ID = "sil-1"
	silence.Status.State = "active"
	attachment := ConvertSilenceToMessageAttachment(silence, alertConfig{ID: "east", Token: "super-secret"})

	require.Len(t, attachment.Actions, 1)
	integration := attachment.Actions[0].Integration
	require.Equal(t, "/plugins/"+manifest.ID+"/api/expire", integration.URL)
	require.Equal(t, "east", integration.Context["config_id"])
	require.Equal(t, "sil-1", integration.Context["silence_id"])

	raw, err := json.Marshal(attachment)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "super-secret")
}

func TestExpireSilenceCommandPermission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		access    access
		want      string
		wantCalls int32
	}{
		{name: "not a channel member", access: accessNone, want: permissionDeniedMsg},
		{name: "channel member", access: accessMember, want: "Silence sil-1 expired.", wantCalls: 1},
		{name: "system admin", access: accessAdmin, want: "Silence sil-1 expired.", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			am, calls := fakeAlertmanager(t)
			api := &plugintest.API{}
			api.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			api.On("LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			mockAccess(api, "user", "alerts", tc.access)

			p := newExpirePlugin(api, am.URL)
			msg, err := p.handleExpireSilence(&model.CommandArgs{UserId: "user", Command: "/alertmanager expire_silence 0 sil-1"})

			require.NoError(t, err)
			require.Equal(t, tc.want, msg)
			require.Equal(t, tc.wantCalls, calls.Load())
		})
	}
}
