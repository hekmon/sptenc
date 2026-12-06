package mkvtoolnix

import "github.com/hekmon/processpriority"

var (
	// ProcessPriority is asked for mkvpropedit's statistics run (GenerateMKVStats): the idle level,
	// the one of every long run sptenc starts (see ffmpeg.ProcessPriority). Its version check
	// (GetMKVPropEditVersion), a short call, asks for nothing.
	ProcessPriority = processpriority.Idle
)
