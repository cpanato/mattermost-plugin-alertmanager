package main

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/mattermost/mattermost/server/public/model"

	"github.com/cpanato/mattermost-plugin-alertmanager/server/alertmanager"
)

const (
	staleExpireButtonMsg = "This button is no longer valid. Run `/alertmanager silences` to get a new one."
	permissionDeniedMsg  = "You don't have permission to expire silences for this alert configuration. You must be a member of its alert channel."
)

// handleExpireAction handles the "Expire Silence" button. Mattermost sets the
// Mattermost-User-Id header to the user who clicked and strips any value sent
// by a client. Buttons posted by older plugin versions call an absolute URL,
// which reaches the plugin without that header, so those are rejected.
func (p *Plugin) handleExpireAction(w http.ResponseWriter, r *http.Request) {
	userID := r.Header.Get("Mattermost-User-Id")
	if userID == "" {
		encodeEphermalMessage(w, staleExpireButtonMsg)
		return
	}

	var action *Action
	if err := json.NewDecoder(r.Body).Decode(&action); err != nil || action == nil || action.Context == nil {
		encodeEphermalMessage(w, "We could not decode the action")
		return
	}

	if action.Context.SilenceID == "" {
		encodeEphermalMessage(w, "Silence ID cannot be empty")
		return
	}

	configID := action.Context.ConfigID
	if configID == "" {
		encodeEphermalMessage(w, staleExpireButtonMsg)
		return
	}

	alertConfig, ok := p.getConfiguration().AlertConfigs[configID]
	if !ok {
		encodeEphermalMessage(w, fmt.Sprintf("Alert configuration %s not found", configID))
		return
	}

	if !p.canExpireSilence(userID, configID) {
		p.API.LogWarn("Denied silence expiration", "user_id", userID, "config_id", configID, "silence_id", action.Context.SilenceID)
		encodeEphermalMessage(w, permissionDeniedMsg)
		return
	}

	silenceDeletedMsg := fmt.Sprintf("Silence %s expired.", action.Context.SilenceID)

	err := alertmanager.ExpireSilence(action.Context.SilenceID, alertConfig.AlertManagerURL, alertConfig.basicAuth())
	if err != nil {
		msg := fmt.Sprintf("failed to expire the silence: %v", err)
		encodeEphermalMessage(w, msg)
		return
	}
	p.API.LogInfo("Silence expired", "user_id", userID, "config_id", configID, "silence_id", action.Context.SilenceID)

	actionPost, errPost := p.API.GetPost(action.PostID)
	if errPost != nil {
		p.API.LogError("AlerManager Update Post Error", "err=", errPost.Error())
		encodeEphermalMessage(w, silenceDeletedMsg)
		return
	}

	// post_id comes from the request body: only rewrite the plugin's own posts
	// in this config's alert channel.
	if actionPost.UserId != p.BotUserID || actionPost.ChannelId != p.alertChannelID(configID) {
		encodeEphermalMessage(w, silenceDeletedMsg)
		return
	}

	attachments := []*model.MessageAttachment{}
	for _, attachment := range actionPost.Attachments() {
		if attachment.Actions == nil {
			attachments = append(attachments, attachment)
			continue
		}
		for _, actionItem := range attachment.Actions {
			if actionItem.Integration != nil && actionItem.Integration.Context["silence_id"] == action.Context.SilenceID {
				updateAttachment := attachment
				updateAttachment.Actions = nil
				updateAttachment.Color = colorExpired
				var silenceMsg string
				userName, errUser := p.API.GetUser(userID)
				if errUser != nil {
					silenceMsg = "Silence expired"
				} else {
					silenceMsg = fmt.Sprintf("Silence expired by %s", userName.Username)
				}

				field := &model.MessageAttachmentField{
					Title: "Expired by",
					Value: silenceMsg,
					Short: false,
				}
				updateAttachment.Fields = append(updateAttachment.Fields, field)
				attachments = append(attachments, updateAttachment)
			} else {
				attachments = append(attachments, attachment)
			}
		}
	}

	updatePost := &model.Post{}
	retainedProps := []string{"override_username", "override_icon_url"}
	updatePost.AddProp("from_webhook", "true")

	for _, prop := range retainedProps {
		if value, ok := actionPost.Props[prop]; ok {
			updatePost.AddProp(prop, value)
		}
	}

	model.ParseMessageAttachment(updatePost, attachments)
	updatePost.Id = actionPost.Id
	updatePost.ChannelId = actionPost.ChannelId
	updatePost.UserId = actionPost.UserId
	if _, err := p.API.UpdatePost(updatePost); err != nil {
		p.API.LogError("AlerManager Update Post Error", "err=", err.Error())
	}

	encodeEphermalMessage(w, silenceDeletedMsg)
}

// canExpireSilence reports whether the user may expire silences on the given
// alert configuration: system admins, and members of the config's alert channel.
func (p *Plugin) canExpireSilence(userID, configID string) bool {
	if userID == "" {
		return false
	}
	if p.API.HasPermissionTo(userID, model.PermissionManageSystem) {
		return true
	}
	channelID := p.alertChannelID(configID)
	if channelID == "" {
		return false
	}
	member, appErr := p.API.GetChannelMember(channelID, userID)
	return appErr == nil && member != nil
}

func encodeEphermalMessage(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	payload := map[string]interface{}{
		"ephemeral_text": message,
	}

	_ = json.NewEncoder(w).Encode(payload)
}
