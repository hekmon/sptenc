// Package mkvtoolnix runs the programs of MKVToolNix on Matroska files.
//
// mkvpropedit, which every encode of sptenc needs, edits a finished file in place: its track
// statistics tags (GenerateMKVStats), the attachments added to it (AddAttachments), the properties
// of a track (SetTrackProperties). mkvmerge and mkvextract are run only to keep a source's Dolby
// Vision or HDR10+: a file described (Identify), a track taken out with its timestamps
// (ExtractTrack), a stream muxed back at them (Merge).
//
// MKVPropEdit is the mkvpropedit run: a bare name looked up in the PATH, or where the installer puts
// it on Windows, which a program can replace by a path before the first call. MKVMerge and MKVExtract
// are looked for beside it first. GetMKVPropEditVersion, GetMKVMergeVersion and
// GetMKVExtractVersion tell whether each one runs.
//
// The tags sptenc writes into its outputs are not made here: they are -metadata flags of ffmpeg,
// built by the package metadata.
//
// Every process is started through the package childprocess, and the long runs ask for
// ProcessPriority.
//
// # WHY NO LANGUAGE IS ASKED OF THE PROGRAMS
//
// Giving them --ui-language, to have their messages in one language, was rejected: mkvmerge v82.0 on
// Linux takes en_US and refuses en, v100 on Windows takes en and refuses en_US. Nothing here depends
// on it: what is read is the exit status, the JSON of mkvmerge -J, the first word of --version and
// the percentages of the statistics run, never a message.
package mkvtoolnix

import "github.com/hekmon/processpriority"

var (
	// ProcessPriority is asked for the long runs, mkvpropedit's statistics (GenerateMKVStats),
	// mkvextract's (ExtractTrack) and mkvmerge's (Merge): the idle level, the one of every long run
	// sptenc starts (see ffmpeg.ProcessPriority). The short calls ask for nothing: the version
	// checks, Identify, SetTrackProperties and AddAttachments.
	ProcessPriority = processpriority.Idle
)
