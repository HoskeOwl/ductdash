package main

import "syscall"

// prSetTHPDisable — PR_SET_THP_DISABLE из linux/prctl.h.
const prSetTHPDisable = 41

// disableHugePages отключает прозрачные большие страницы для процесса. Если в системе они включены
// всегда (enabled=always), ядро выдаёт куче и кэшу SQLite куски по 2 МБ, и занятыми считаются
// даже те, где нужна пара страниц.
func disableHugePages() error {
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetTHPDisable, 1, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
