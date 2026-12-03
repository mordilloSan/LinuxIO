package terminal

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestModesFollowPrivateModeSequences(t *testing.T) {
	m := newModes()
	fresh := newModes()
	require.Empty(t, m.since(&fresh))

	// Several modes in one sequence, and one split across two reads.
	m.feed([]byte("text\x1b[?1049;1h more \x1b[?20"))
	m.feed([]byte("04h\x1b[?25l"))
	require.Equal(t, "\x1b[?1049h\x1b[?1h\x1b[?25l\x1b[?2004h", string(m.since(&fresh)))

	// What a terminal already shows is not sent again.
	shown := newModes()
	shown.feed([]byte("\x1b[?2004h\x1b[?25l"))
	require.Equal(t, "\x1b[?1049h\x1b[?1h", string(m.since(&shown)))

	// A mode that went off after the terminal saw it go on is turned off.
	m.feed([]byte("\x1b[?2004l"))
	require.Equal(t, "\x1b[?1049h\x1b[?1h\x1b[?2004l", string(m.since(&shown)))
}

func TestModesReadOlderAlternateScreenNamesAndAReset(t *testing.T) {
	fresh := newModes()

	m := newModes()
	m.feed([]byte("\x1b[?47h"))
	require.Equal(t, "\x1b[?1049h", string(m.since(&fresh)))
	m.feed([]byte("\x1b[?1047l"))
	require.Empty(t, m.since(&fresh))

	// What vim and less send to take the cursor keys and the keypad.
	m.feed([]byte("\x1b[?1h\x1b="))
	require.Equal(t, "\x1b[?1h\x1b=", string(m.since(&fresh)))
	m.feed([]byte("\x1b[?1l\x1b>"))
	require.Empty(t, m.since(&fresh))

	// `reset` puts a terminal back as it started.
	m.feed([]byte("\x1b[?1h\x1b[?25l\x1b=\x1bc"))
	require.Empty(t, m.since(&fresh))
}

func TestModesIgnoreWhatIsNotAPrivateModeSequence(t *testing.T) {
	fresh := newModes()
	m := newModes()
	// A colour, a cursor move with the same final byte, an untracked mode,
	// and a sequence that an escape cuts short.
	m.feed([]byte("\x1b[1;31m\x1b[4h\x1b[?7h\x1b[?12\x1b[2J\x1b[?99999999999999999999h"))
	require.Empty(t, m.since(&fresh))
}
