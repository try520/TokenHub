package server

import "strings"

// requestUserMessageRows converts rows read from request_user_messages into the
// display shape used by the admin audit table. Display names are resolved from
// IDs here rather than on the request hot path.
func (s *Server) requestUserMessageRows(messages []RequestUserMessage) []RequestLog {
	rows := make([]RequestLog, 0, len(messages))
	if len(messages) == 0 {
		return rows
	}

	usersByID := make(map[string]AdminUser)
	for _, user := range s.store.ListAdminUsers() {
		usersByID[user.ID] = user
	}
	teamsByID := make(map[string]string)
	for _, team := range s.store.ListResources("teams") {
		teamsByID[team.ID] = team.Name
	}

	for _, message := range messages {
		rows = append(rows, RequestLog{
			ID:          message.ID,
			RequestID:   message.RequestID,
			ProjectID:   message.ProjectID,
			APIKeyID:    message.APIKeyID,
			ModelName:   message.ModelName,
			CreatedAt:   message.CreatedAt,
			UserContent: message.UserContent,
			Sender:      resolveSenderName(message.AttributedUser, usersByID),
			TeamName:    resolveTeamName(message.TeamID, teamsByID),
		})
	}
	return rows
}

func resolveSenderName(userID string, usersByID map[string]AdminUser) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ""
	}
	if user, ok := usersByID[userID]; ok {
		if name := strings.TrimSpace(user.Name); name != "" {
			return name
		}
		if name := strings.TrimSpace(user.Username); name != "" {
			return name
		}
		if name := strings.TrimSpace(user.Email); name != "" {
			return name
		}
	}
	return userID
}

func resolveTeamName(teamID string, teamsByID map[string]string) string {
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return ""
	}
	if name := strings.TrimSpace(teamsByID[teamID]); name != "" {
		return name
	}
	return teamID
}
