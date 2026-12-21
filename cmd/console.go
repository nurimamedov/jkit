package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/ysmaoui/jkit/internal/api"
	"github.com/ysmaoui/jkit/internal/config"
	"github.com/ysmaoui/jkit/internal/output"
)

func init() {
	cmd := &cobra.Command{Use: "console JOB BUILD --json", Short: "Stream a bounded, redacted console as JSON lines", Args: cobra.ExactArgs(2), RunE: runConsole}
	cmd.Flags().String("regex", "", "RE2 filter applied to redacted log lines")
	cmd.Flags().Bool("follow", false, "Follow new console lines until completion or deadline")
	cmd.Flags().Int("tail", 80, "Initial physical lines before filtering (0 starts at first line)")
	rootCmd.AddCommand(cmd)
}

const consoleStreamBytes = 64 << 20
const consoleStreamLineBytes = 8192
const consoleStreamRecords = 5000

var errConsoleStreamBound = errors.New("console stream bound reached")

var consoleSecretLine = regexp.MustCompile(`(?i)(\b[\w.-]*(?:password|passwd|secret|token|credential|api[_-]?key|private[_-]?key|access[_-]?key|authorization|cookie|session[_-]?id|signature)[\w.-]*["']?\s*[:=]|--(?:password|passwd|secret|token|credential|api-key|private-key|access-key)\b|\b(?:bearer|basic)\s+[A-Za-z0-9+/_.=-]{6,}|\b(?:gh[pousr]_|github_pat_|glpat-|AKIA|ASIA)[A-Za-z0-9_-]{12,}|\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|(?:--user|-u)\s+[^\s]+:[^\s]+|<(?:password|passwd|token|secret|credential|apiKey|privateKey|authorization)>|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)

type consoleRedactor struct {
	token      string
	privateKey bool
}

func (r *consoleRedactor) redact(line string) string {
	line = output.StripControl(output.SanitizeLog(line))
	if strings.Contains(line, "-----BEGIN ") && strings.Contains(line, "PRIVATE KEY-----") {
		r.privateKey = true
	}
	if r.privateKey {
		if strings.Contains(line, "-----END ") && strings.Contains(line, "PRIVATE KEY-----") {
			r.privateKey = false
		}
		return "[redacted]"
	}
	if consoleSecretLine.MatchString(line) {
		return "[redacted]"
	}
	if r.token != "" {
		line = strings.ReplaceAll(line, r.token, "[redacted]")
	}
	return output.RedactURLCredentials(line)
}

type consoleRecord struct {
	Type     string `json:"type"`
	Sequence int    `json:"sequence"`
	Text     string `json:"text"`
	dropped  bool
}
type consoleSummary struct {
	Type         string `json:"type"`
	State        string `json:"state"`
	Lines        int    `json:"lines"`
	Matched      int    `json:"matched"`
	OmittedLines int    `json:"omittedLines"`
}
type consoleWriter struct {
	ctx                     context.Context
	out                     *json.Encoder
	match                   *regexp.Regexp
	redactor                consoleRedactor
	tail                    int
	initial                 bool
	ring                    []consoleRecord
	ringNext                int
	buf                     []byte
	tooLong                 bool
	bytes                   int
	lines, matched, omitted int
}

func (w *consoleWriter) emit(row consoleRecord) error {
	if !w.match.MatchString(row.Text) {
		return nil
	}
	if w.matched >= consoleStreamRecords {
		return errConsoleStreamBound
	}
	if err := w.out.Encode(row); err != nil {
		return err
	}
	w.matched++
	return nil
}
func (w *consoleWriter) line() error {
	w.lines++
	row := consoleRecord{Type: "line", Sequence: w.lines}
	if w.tooLong {
		row.dropped = true
		w.omitted++
		// A dropped line can start a private key block. Mask until a known end.
		w.redactor.privateKey = true
	} else {
		row.Text = w.redactor.redact(string(bytes.TrimSuffix(w.buf, []byte("\r"))))
	}
	if w.initial && w.tail > 0 {
		if len(w.ring) < w.tail {
			w.ring = append(w.ring, row)
		} else {
			if !w.ring[w.ringNext].dropped {
				w.omitted++
			}
			w.ring[w.ringNext] = row
			w.ringNext = (w.ringNext + 1) % w.tail
		}
	} else if !row.dropped {
		if err := w.emit(row); err != nil {
			return err
		}
	}
	w.buf = w.buf[:0]
	w.tooLong = false
	return nil
}

func (w *consoleWriter) Write(p []byte) (int, error) {
	for i, b := range p {
		if w.ctx.Err() != nil {
			return i, w.ctx.Err()
		}
		if w.bytes >= consoleStreamBytes {
			return i, errConsoleStreamBound
		}
		w.bytes++
		if b == '\n' {
			if err := w.line(); err != nil {
				return i, err
			}
		} else if len(w.buf) >= consoleStreamLineBytes {
			w.tooLong = true
		} else if !w.tooLong {
			w.buf = append(w.buf, b)
		}
	}
	return len(p), nil
}
func (w *consoleWriter) catchUp() error {
	w.initial = false
	for i := range w.ring {
		row := w.ring[(w.ringNext+i)%len(w.ring)]
		if row.dropped {
			continue
		}
		if err := w.emit(row); err != nil {
			return err
		}
	}
	w.ring = nil
	return nil
}

func runConsole(cmd *cobra.Command, args []string) error {
	jsonMode, _ := cmd.Flags().GetBool("json")
	verbose, _ := cmd.Flags().GetBool("verbose")
	tmpl, _ := cmd.Flags().GetString("format")
	branch, _ := cmd.Flags().GetString("branch")
	tail, _ := cmd.Flags().GetInt("tail")
	follow, _ := cmd.Flags().GetBool("follow")
	pattern, _ := cmd.Flags().GetString("regex")
	timeoutText, _ := cmd.Flags().GetString("timeout")
	timeout, e := time.ParseDuration(timeoutText)
	job := args[0]
	build, buildErr := strconv.Atoi(args[1])
	if !jsonMode || verbose || tmpl != "" || branch != "" || timeout < time.Second || timeout > 120*time.Second || e != nil || tail < 0 || tail > 1000 || len(pattern) > 512 ||
		api.ValidateConfigJob(job) != nil || !strings.HasPrefix(job, "ALPHA/") && !strings.HasPrefix(job, "BETA/") || buildErr != nil || build <= 0 || strconv.Itoa(build) != args[1] {
		return errors.New("console requires canonical ALPHA/BETA job, explicit positive build, --json, 0-1000 tail, 1-120s timeout and no verbose, format or branch override")
	}
	match, e := regexp.Compile(pattern)
	if e != nil {
		return errors.New("invalid RE2 expression")
	}
	cfg, e := config.Load()
	if e != nil {
		return errors.New("cannot load Jenkins configuration")
	}
	host, hc, e := cfg.DefaultHost()
	if h, _ := cmd.Flags().GetString("host"); h != "" {
		host, hc, e = cfg.ResolveHost(h)
	}
	if e != nil {
		return errors.New("configured Jenkins host unavailable")
	}
	parsed, e := url.Parse(host)
	if e != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Scheme != "https" && (parsed.Scheme != "http" || parsed.Hostname() != "localhost" && !net.ParseIP(parsed.Hostname()).IsLoopback())) {
		return errors.New("console requires configured HTTPS or loopback host")
	}
	client := api.NewClient(host, hc.User, hc.Token, api.WithTimeout(timeout), api.WithNoRedirects())
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()
	log := client.NewProgressiveLog(fmt.Sprintf("%s/%d/logText/progressiveText", api.NormalizeJobPath(job), build), 0)
	writer := &consoleWriter{ctx: ctx, out: json.NewEncoder(cmd.OutOrStdout()), match: match, redactor: consoleRedactor{token: hc.Token}, tail: tail, initial: true}
	state, err := followConsoleJSON(ctx, log, writer, follow)
	if e := writer.out.Encode(consoleSummary{Type: "summary", State: state, Lines: writer.lines, Matched: writer.matched, OmittedLines: writer.omitted}); e != nil {
		return errors.New("console output failed")
	}
	return err
}

func followConsoleJSON(ctx context.Context, log *api.ProgressiveLog, w *consoleWriter, follow bool) (string, error) {
	for {
		more, err := log.Read(ctx, w)
		switch {
		case ctx.Err() != nil:
			return "timeout", nil
		case errors.Is(err, errConsoleStreamBound):
			return "limit", nil
		case err != nil:
			return "unavailable", errors.New("jenkins progressive console read failed")
		case log.Stalled():
			return "unavailable", errors.New("jenkins progressive console cannot advance")
		}
		if !more && len(w.buf) > 0 {
			if err = w.line(); err != nil {
				if errors.Is(err, errConsoleStreamBound) {
					return "limit", nil
				}
				return "unavailable", errors.New("console output failed")
			}
		}
		if !more || log.CaughtUp() {
			if w.initial {
				if err = w.catchUp(); err != nil {
					if errors.Is(err, errConsoleStreamBound) {
						return "limit", nil
					}
					return "unavailable", errors.New("console output failed")
				}
			}
			if !more {
				return "completed", nil
			}
			if !follow {
				return "snapshot", nil
			}
			timer := time.NewTimer(consolePollInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return "timeout", nil
			case <-timer.C:
			}
		}
	}
}

var _ io.Writer = (*consoleWriter)(nil)
