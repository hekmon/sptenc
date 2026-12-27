package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hekmon/sptenc/childprocess"
)

// Cover is a picture attached to a file, as ffmpeg reads it: a video stream of one picture with
// the attached_pic disposition (an image attached to a Matroska file, the covr atom of an MP4
// file). RemuxSwapVideo leaves the original's covers out of its output (see its stream mapping),
// and the caller adds them back as attachments of the output (see FileCovers and ExtractCover).
type Cover struct {
	// StreamIndex is the index of the cover among the streams of its file, as ffprobe numbers them.
	StreamIndex int
	// Name is the file name the file declares for the cover (Matroska), or one made from its
	// position among the covers and its codec where it declares none (MP4): cover.png for the
	// first, cover_2.jpg for the second, and so on.
	Name string
	// MIMEType is the MIME type the file declares for the cover (Matroska), or the one of its
	// codec where it declares none (MP4: image/jpeg, image/png or image/bmp). Empty when neither
	// tells it: such a cover can not be added as an attachment without a guess.
	MIMEType string
	// Description is the description the file declares for the cover, empty when it declares none
	// (ffmpeg reads a Matroska attachment's FileDescription as the title of its stream; MP4 holds
	// none).
	Description string
	// Path is where ExtractCover wrote the cover's bytes, empty before.
	Path string
}

// coverCodecs gives the MIME type and the file name extension of the codecs ffmpeg reads a cover
// as: the three an MP4 covr atom can hold (libavformat/mov.c: JPEG, PNG and BMP), and the other
// image types ffmpeg reads from a Matroska attachment (libavformat/matroska.c,
// ff_mkv_image_mime_tags), whose MIME type the attachment always declares.
var coverCodecs = map[CodecName]struct{ mimeType, extension string }{
	"mjpeg": {"image/jpeg", ".jpg"},
	"png":   {"image/png", ".png"},
	"bmp":   {"image/bmp", ".bmp"},
	"gif":   {"image/gif", ".gif"},
	"tiff":  {"image/tiff", ".tif"},
	"webp":  {"image/webp", ".webp"},
}

// FileCovers returns the covers of a probed file, in the order ffprobe lists them, with what the
// file declares of each (see Cover): the video streams holding the attached_pic disposition.
//
// # WHY THE TAGS ARE READ THAT WAY
//
// ffmpeg's Matroska demuxer gives an image attachment's FileName, MediaType and FileDescription as
// the filename, mimetype and title tags of its stream (ffprobe 9.0.2 and the master build of
// 2026-12, N-130592, on a cover declaring all three), and its MP4 demuxer gives a covr atom no tag:
// its name and MIME type are then made from its codec, the file having no other to give. The keys
// are read whatever their case, ffprobe printing the key each demuxer set, and their values as they
// are, spaces included: what the original declares is written back, an empty value declaring
// nothing. The description is the title of the stream: a demuxer giving another kind of title there
// would have it taken for one (none was met).
//
// Rejected: naming the covers of an MP4 file as Matroska's convention does (cover, small_cover,
// cover_land). Those names say which cover is which, which the MP4 file does not tell.
func FileCovers(stats *FFProbeStats) (covers []Cover) {
	for _, stream := range stats.Streams {
		if stream.CodecType != "video" || stream.Disposition.AttachedPic == 0 {
			continue
		}
		tag := func(key string) string {
			for name, value := range stream.Tags {
				if strings.EqualFold(name, key) {
					return value
				}
			}
			return ""
		}
		cover := Cover{
			StreamIndex: stream.Index,
			Name:        tag("filename"),
			MIMEType:    tag("mimetype"),
			Description: tag("title"),
		}
		codec := coverCodecs[stream.CodecName]
		if cover.MIMEType == "" {
			cover.MIMEType = codec.mimeType
		}
		if cover.Name == "" {
			cover.Name = "cover"
			if position := len(covers) + 1; position > 1 {
				cover.Name += "_" + strconv.Itoa(position)
			}
			cover.Name += codec.extension
		}
		covers = append(covers, cover)
	}
	return
}

// ExtractCoverConfig holds the parameters of ExtractCover.
type ExtractCoverConfig struct {
	// Input
	File  string
	Cover Cover // from FileCovers on the probe of File
	// Output
	Dir string // an existing directory, where the cover is written as cover_<stream index>
	// Reporting
	Debug func(msg string)
}

// ExtractCover writes the bytes of config.Cover into config.Dir, in one run of ffmpeg, and returns
// the cover with its Path set.
//
// # WHY A STREAM COPY INTO THE IMAGE2PIPE MUXER
//
// ffmpeg hands a cover over as a single packet holding the attached file whole (the Matroska
// attachment's data, the covr atom's image), and the image2pipe muxer writes the packets of a
// stream copy as they are: the bytes written are the bytes attached, checked with cmp on a PNG and
// a JPEG cover of a Matroska file and of an MP4 file, with ffmpeg 9.0.2 and the master build of
// 2026-12 (N-130592). It writes them whatever ffmpeg could read of the picture: a PNG attached to
// a Matroska file as image/jpeg is an mjpeg cover of 0x0 to ffmpeg, which the rawvideo muxer
// refused ("Could not write header", both builds) where image2pipe wrote its bytes, the PNG's.
// Rejected: the rawvideo muxer, for that reason; -dump_attachment, made for attachments, which
// writes nothing for a cover (status 0, no file, master build), the cover being a video stream to
// ffmpeg and not an attachment stream; the image2 muxer, which picks its behaviour from the file
// name's extension, the original's to choose.
//
// # WHY ONE COVER PER RUN
//
// A run copying every cover failed on the one ffmpeg could not write, and lost the others with it:
// one run per cover costs one start each (a file holds a few) and a failure that cover alone.
//
// # WHY FROM THE LAST SECOND OF THE FILE
//
// ffmpeg hands the cover over when it opens the file, and again after a seek, then reads the file to its
// end, every packet of it discarded: 346 s for a cover of 115 kB in a film of 49 GiB, where it takes
// 0.06 s from the last second (-sseof), the same bytes, both builds. A limit on the output (-frames:v 1,
// -t) does not stop it: it is looked at on the next packet, and a cover has one.
//
// Not a long run then, so no priority is asked for, as for the other short calls of this package
// (GetStreamsInfos).
func ExtractCover(ctx context.Context, config ExtractCoverConfig) (cover Cover, err error) {
	if config.File == "" {
		return cover, errors.New("input path cannot be empty")
	}
	if config.Dir == "" {
		return cover, errors.New("output directory cannot be empty")
	}
	cover = config.Cover
	cover.Path = filepath.Join(config.Dir, fmt.Sprintf("cover_%d", cover.StreamIndex))
	args := []string{"-y", "-loglevel", "error", "-nostdin", "-sseof", "-1", "-i", config.File,
		"-map", fmt.Sprintf("0:%d", cover.StreamIndex),
		"-c", "copy",
		"-f", "image2pipe",
		cover.Path,
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Extract the cover %s with: %s", cover.Name, getPrintableCMDLine(FFMPEGBinary, args)))
	}
	cmd := childprocess.CommandContext(ctx, FFMPEGBinary, args...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Run(); err != nil {
		return Cover{}, fmt.Errorf("error during %s execution: %w\n%s\n%s", FFMPEGBinary, err,
			strings.TrimSpace(output.String()), getPrintableCMDLine(FFMPEGBinary, args))
	}
	return cover, nil
}
