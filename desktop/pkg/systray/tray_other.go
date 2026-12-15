//go:build !windows

package systray

type Tray struct{}

func Start(appName string, onShow func(), onExit func()) *Tray {
	return &Tray{}
}

func StartWithOptions(appName, regName, iconExePath string, onShow func(), onExit func()) *Tray {
	return &Tray{}
}

func RemoveAutoStart(appName string) error {
	return nil
}

func (t *Tray) Stop() {}
