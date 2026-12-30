// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package protocol

import (
	"fmt"
	"regexp"
	"strconv"
)

// Version stands for the whole protocol. It goes up with every change that
// makes two versions incompatible. Invitation.kt in the app has it too.
const Version = 1

// A pairing QR starts with one of these, followed by the version and a space.
// That has to stay the same in all versions.
const (
	SessionInvitation = "QROC-SESSION"
	FilesInvitation   = "QROC-FILES"
)

var invitation = regexp.MustCompile("^(?:" + SessionInvitation + "|" + FilesInvitation + ")(0|[1-9][0-9]{0,3}) ")

// InvitationVersion returns the version of the protocol that a pairing QR is
// for. It reports false for any other code.
func InvitationVersion(text string) (int, bool) {
	match := invitation.FindStringSubmatch(text)
	if match == nil {
		return 0, false
	}
	version, err := strconv.Atoi(match[1])
	return version, err == nil
}

const (
	// PairNamespace applies only to the introduction and confirmation.
	PairNamespace = "pair@qroc.pxy.se"
	// MessageNamespace applies to messages and file requests from the phone.
	MessageNamespace = "message@qroc.pxy.se"
	// FileNamespace separates file blocks from messages and pairing.
	FileNamespace = "files@qroc.pxy.se"
)

var challenge = regexp.MustCompile("^[A-Z2-7]{26,64}$")

// ValidChallenge checks the alphabet and length of a challenge or pairing code.
func ValidChallenge(text string) bool { return challenge.MatchString(text) }

// Introduction binds the first reply to the invitation.
func Introduction(challenge string) string { return "qroc pairing v1 " + challenge }

// ConfirmationPrefix precedes the base64 session secret.
func ConfirmationPrefix(challenge string) string { return "qroc confirm v1 " + challenge + " " }

// MessagePrefix binds a message to its place in the session.
func MessagePrefix(counter uint64) string { return fmt.Sprintf("qroc scan v1 %d\n", counter) }
