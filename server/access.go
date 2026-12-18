package main

import (
	"sort"

	"github.com/mattermost/mattermost/server/public/model"
)

const noAccessibleConfigsMsg = "You don't have access to any alert configuration. You must be a member of an alert channel."

// canAccessAlertConfig reports whether the user may use the given alert
// configuration: list its alerts, status and silences, and expire its
// silences. System admins and members of the config's alert channel may.
func (p *Plugin) canAccessAlertConfig(userID, configID string) bool {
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

// accessibleAlertConfigs returns the alert configurations the user may use,
// sorted by ID.
func (p *Plugin) accessibleAlertConfigs(userID string) []alertConfig {
	var configs []alertConfig
	for id, config := range p.getConfiguration().AlertConfigs {
		if p.canAccessAlertConfig(userID, id) {
			configs = append(configs, config)
		}
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].ID < configs[j].ID })
	return configs
}

// commandAlertConfigs returns the alert configurations a slash command may act
// on for the user. When there are none, it returns the message to show instead.
func (p *Plugin) commandAlertConfigs(userID string) ([]alertConfig, string) {
	if len(p.getConfiguration().AlertConfigs) == 0 {
		return nil, "No alert managers are configured!"
	}
	configs := p.accessibleAlertConfigs(userID)
	if len(configs) == 0 {
		return nil, noAccessibleConfigsMsg
	}
	return configs, ""
}

// newCommandPost returns a bot post for a config's alert channel. It keeps the
// command's thread only when the command ran in that channel, since a thread
// root from another channel would make the post invalid.
func (p *Plugin) newCommandPost(args *model.CommandArgs, configID string) *model.Post {
	channelID := p.alertChannelID(configID)
	post := &model.Post{ChannelId: channelID, UserId: p.BotUserID}
	if args.ChannelId == channelID {
		post.RootId = args.RootId
	}
	return post
}
