package mkvtoolnix

import "github.com/hekmon/processpriority"

var (
	// ProcessPriority is asked for mkvpropedit: the idle level, the one of every heavy process
	// sptenc starts (see ffmpeg.ProcessPriority).
	ProcessPriority = processpriority.Idle
)
