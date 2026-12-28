package mkvtoolnix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hekmon/sptenc/childprocess"
)

// Attachment is a file to attach to a Matroska file, with what the attachment declares of it.
type Attachment struct {
	Path        string // the file whose bytes are attached
	Name        string // the attachment's FileName
	MIMEType    string // the attachment's MediaType
	Description string // the attachment's FileDescription, none when empty
}

// AddAttachmentsConfig holds the parameters of AddAttachments.
type AddAttachmentsConfig struct {
	// Input and output: the Matroska file edited in place
	Path        string
	Attachments []Attachment
	// OptionsDir is an existing directory where the arguments of mkvpropedit are written, as the
	// option file attachments.json (see AddAttachments)
	OptionsDir string
	// Reporting
	Debug func(msg string)
}

// AddAttachments adds config.Attachments to the Matroska file config.Path, in place, in one run of
// mkvpropedit, each with its name, its MIME type and its description when it has one.
//
// On macOS, mkvpropedit (v104.0) writes the name and the description in decomposed Unicode, through
// an option file as on its command line: é, given as U+00E9, is written as e followed by U+0301.
// They read the same and are other bytes, which a program comparing them must know; a few
// characters, such as the angstrom sign U+212B, are replaced for good. The attached file's bytes are
// not changed.
//
// # WHY THE ARGUMENTS GO THROUGH AN OPTION FILE
//
// mkvpropedit reads any argument starting with '@' as the name of an option file, whatever option
// it follows, and the names and descriptions come from the file the attachments were taken from:
// given --attachment-description @x on its command line, mkvpropedit v82.0 failed with "The file
// 'x' could not be opened for reading" and exit status 2. The arguments are written instead as
// the JSON array of strings mkvpropedit reads from an option file (mkvmerge(1), OPTION FILES),
// UTF-8 whatever the platform, and given as its only argument: the same description, and a name
// holding '@', a space, an accented letter and quotes, were attached as they were written. That
// argument is '@' and the option file's path, one starting with '@' given from the current
// directory (pathArgument): mkvpropedit v82.0 reads @@options/attachments.json as the option file
// @options/attachments.json, v100.0 as a file to edit named @options/attachments.json ("Nothing to
// do", exit status 2). The paths inside the file are read as they are written.
//
// Refusing or rewriting such names and descriptions was rejected: they are the original's to keep.
// Run with mkvpropedit v82.0; the oldest version reading JSON option files is not known.
//
// # WHY ANY STATUS BUT 0 IS A FAILURE
//
// Status 1 means warnings, after which "the resulting files might be ok or not" (mkvpropedit(1),
// EXIT CODES): the caller is told the attachments may be missing, with mkvpropedit's output.
//
// Not a long run: 0.016 s to attach a cover to an 80 MB file, where the statistics run took
// 0.056 s on the same file, in the page cache both times, so no priority is asked for, as for the
// version check.
func AddAttachments(ctx context.Context, config AddAttachmentsConfig) (err error) {
	if config.Path == "" {
		return errors.New("input path cannot be empty")
	}
	if filepath.Ext(config.Path) != ".mkv" {
		return errors.New("file is not mkv")
	}
	if config.OptionsDir == "" {
		return errors.New("options directory cannot be empty")
	}
	if len(config.Attachments) == 0 {
		return nil
	}
	args := []string{config.Path}
	for _, attachment := range config.Attachments {
		if attachment.Path == "" || attachment.Name == "" || attachment.MIMEType == "" {
			return fmt.Errorf("attachment %+v lacks its file, its name or its MIME type", attachment)
		}
		args = append(args,
			"--attachment-name", attachment.Name,
			"--attachment-mime-type", attachment.MIMEType,
		)
		if attachment.Description != "" {
			args = append(args, "--attachment-description", attachment.Description)
		}
		args = append(args, "--add-attachment", attachment.Path)
	}
	options, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("failed to write the arguments of %s: %w", MKVPropEdit, err)
	}
	optionsFile := filepath.Join(config.OptionsDir, "attachments.json")
	if err = os.WriteFile(optionsFile, options, 0o600); err != nil {
		return fmt.Errorf("failed to write the option file of %s: %w", MKVPropEdit, err)
	}
	if config.Debug != nil {
		config.Debug(fmt.Sprintf("Add attachments with: %s \"@%s\", %s holding %s", MKVPropEdit, pathArgument(optionsFile), optionsFile, options))
	}
	cmd := childprocess.CommandContext(ctx, MKVPropEdit, "@"+pathArgument(optionsFile))
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("error during %s execution: %w\n%s", MKVPropEdit, err, strings.TrimSpace(output.String()))
	}
	return nil
}
