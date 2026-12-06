package webui

import (
	"context"

	"golang.org/x/sys/windows"
)

func openDefaultBrowser(ctx context.Context, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	url, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), url, nil, nil, windows.SW_SHOWNORMAL)
}
