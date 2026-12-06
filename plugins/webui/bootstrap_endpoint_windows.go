package webui

import "golang.org/x/sys/windows"

func coreEndpoint(projectID string) string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ""
	}
	return `\\.\pipe\teamup-v1-` + user.User.Sid.String() + "-" + projectID
}
