package plugin

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/nwverse/ensemble/pluginsdk"
)

// envAllowlist are the only variables of Ensemble's own environment a plugin gets: enough to find programs, write
// temporary files, format text, reach the network through the configured proxy and trust its certificates. Nothing
// else is inherited, so a Hub token or any other secret in Ensemble's environment never reaches a plugin.
var envAllowlist = []string{
	"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TZ",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
}

// envProtocol tells the plugin the newest protocol version the host speaks, before the handshake.
const envProtocol = "ENSEMBLE_PLUGIN_PROTOCOL"

// maxStderrLine is the most of one line of a plugin's stderr written to the host's log.
const maxStderrLine = 512

// Timings of a program's end; variables so that tests can shorten them.
var (
	// shutdownWait bounds the "shutdown" call on Close.
	shutdownWait = 2 * time.Second
	// exitWait is how long a program has to exit once its stdin is closed before it is killed.
	exitWait = 3 * time.Second
	// exitGrace is how long, after the program exited, the host keeps reading what it wrote last before ending the
	// connection (a grandchild holding the program's stdout open would otherwise keep it open forever).
	exitGrace = 2 * time.Second
)

// pluginEnv is a plugin's environment: the allowlisted variables Ensemble has, then extra, then the protocol version.
// A later entry of the same name wins (os/exec keeps the last).
func pluginEnv(extra []string) []string {
	var env []string
	for _, k := range envAllowlist {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, extra...)
	return append(env, envProtocol+"="+strconv.Itoa(pluginsdk.ProtocolVersion))
}

// process is a running plugin program.
type process struct {
	cmd    *exec.Cmd
	stdin  *os.File      // the host's end of the program's stdin
	stdout *os.File      // the host's end of the program's stdout
	exited chan struct{} // closed once the program exited and was reaped
}

// launch starts spec's program. Its lifetime is not tied to any context: it runs until Close stops it or it exits on
// its own. The pipes are the host's own *os.File pairs rather than exec's StdinPipe/StdoutPipe, so that reaping the
// program never races with reading what it wrote last.
func launch(spec Spec, opts Options, log *slog.Logger) (*process, error) {
	cmd := exec.Command(spec.command(), spec.Manifest.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = pluginEnv(opts.Env)

	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	err = cmd.Start()
	// The program has its own copies of its ends now (or never will).
	closeAll(inR, outW, errW)
	if err != nil {
		closeAll(inW, outR, errR)
		return nil, fmt.Errorf("plugin %s: starting %s: %w", spec.Manifest.Name, spec.command(), err)
	}
	p := &process{cmd: cmd, stdin: inW, stdout: outR, exited: make(chan struct{})}
	go forwardStderr(errR, log)
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// conn is the connection to the program. When the program exits the connection ends, after exitGrace at the latest.
func (p *process) conn(name string, opts Options, log *slog.Logger) *rpcConn {
	c := newRPCConn(name, log, opts.CallTimeout, p.stdout, p.stdin, p.stdin.Close, func() error {
		return errors.Join(p.stdin.Close(), p.stdout.Close())
	})
	go func() {
		select {
		case <-c.done:
		case <-p.exited:
			select {
			case <-c.done:
			case <-time.After(exitGrace):
				c.end(errors.New("the plugin's program exited"))
			}
		}
	}()
	return c
}

// stop ends the program: it waits up to exitWait for it to exit (its stdin should be closed by then), then kills it.
func (p *process) stop() {
	select {
	case <-p.exited:
		return
	case <-time.After(exitWait):
	}
	_ = p.cmd.Process.Kill()
	<-p.exited
}

// kill ends the program at once.
func (p *process) kill() {
	_ = p.cmd.Process.Kill()
	<-p.exited
}

// forwardStderr writes each line of the program's stderr to the host's log at debug, cut to maxStderrLine bytes.
func forwardStderr(r *os.File, log *slog.Logger) {
	defer r.Close()
	br := bufio.NewReaderSize(r, 4096)
	var line []byte
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(line) < maxStderrLine {
			line = append(line, frag[:min(len(frag), maxStderrLine-len(line))]...)
		}
		if err != nil {
			if len(line) > 0 {
				log.Debug("plugin stderr", "line", clipBytes(string(line), maxStderrLine))
			}
			if err != io.EOF {
				log.Debug("plugin stderr ended", "err", err)
			}
			return
		}
		if isPrefix {
			continue
		}
		log.Debug("plugin stderr", "line", clipBytes(string(line), maxStderrLine))
		line = line[:0]
	}
}
