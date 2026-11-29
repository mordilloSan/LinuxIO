package terminal

import "strconv"

// altScreen is the mode of the alternate screen, which a full-screen program
// (vim, less, htop) draws on.
const altScreen = 1049

// trackedModes are the DEC private modes a terminal has to be in to show and
// drive what runs in it: the alternate screen first, since the others apply
// to the screen they are set on; application cursor keys; the cursor's
// visibility; mouse reporting and its encoding; focus reports; bracketed
// paste, which a shell has on exactly while it reads at its prompt.
var trackedModes = [...]int{altScreen, 1, 25, 1000, 1002, 1003, 1004, 1005, 1006, 1015, 2004}

// modes follows the tracked modes through a shell's output. A page that comes
// back gets only the tail of that output, and a mode set before the tail
// began is not in it.
type modes struct {
	on [len(trackedModes)]bool
	// The application keypad, which `ESC =` and `ESC >` turn on and off.
	keypad bool

	// Where the reader is in `ESC [ ? Pm h` / `ESC [ ? Pm l`, across reads.
	state  uint8
	param  int
	params [8]int
	count  int
}

const (
	modeGround uint8 = iota
	modeEscape
	modeCSI
	modePrivate
)

func newModes() modes {
	var m modes
	m.reset()
	return m
}

// reset is the state of a new terminal: only the cursor is on.
func (m *modes) reset() {
	for i, mode := range trackedModes {
		m.on[i] = mode == 25
	}
	m.keypad = false
}

func (m *modes) feed(data []byte) {
	for _, b := range data {
		switch {
		case b == 0x1b:
			m.state = modeEscape
		case m.state == modeEscape:
			m.state = modeGround
			switch b {
			case '[':
				m.state = modeCSI
			case 'c': // RIS, what `reset` sends
				m.reset()
			case '=':
				m.keypad = true
			case '>':
				m.keypad = false
			}
		case m.state == modeCSI:
			m.state = modeGround
			if b == '?' {
				m.state, m.param, m.count = modePrivate, 0, 0
			}
		case m.state == modePrivate:
			switch {
			case b >= '0' && b <= '9':
				if m.param < 100000 {
					m.param = m.param*10 + int(b-'0')
				}
			case b == ';':
				m.push()
			case b == 'h' || b == 'l':
				m.push()
				m.set(b == 'h')
				m.state = modeGround
			default:
				m.state = modeGround
			}
		}
	}
}

func (m *modes) push() {
	if m.count < len(m.params) {
		m.params[m.count] = m.param
		m.count++
	}
	m.param = 0
}

func (m *modes) set(on bool) {
	for _, param := range m.params[:m.count] {
		// 47 and 1047 are older names of the alternate screen.
		if param == 47 || param == 1047 {
			param = altScreen
		}
		for i, mode := range trackedModes {
			if mode == param {
				m.on[i] = on
			}
		}
	}
}

// since is what takes a terminal that is in the modes of shown into the
// modes of m.
func (m *modes) since(shown *modes) []byte {
	var out []byte
	for i, mode := range trackedModes {
		if m.on[i] == shown.on[i] {
			continue
		}
		out = append(out, "\x1b[?"...)
		out = strconv.AppendInt(out, int64(mode), 10)
		if m.on[i] {
			out = append(out, 'h')
		} else {
			out = append(out, 'l')
		}
	}
	if m.keypad != shown.keypad {
		if m.keypad {
			out = append(out, "\x1b="...)
		} else {
			out = append(out, "\x1b>"...)
		}
	}
	return out
}
