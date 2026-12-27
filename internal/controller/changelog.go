package controller

import "log/slog"

// changeLog logs the state of things when it changes, not every time. The
// initial state is expected to be good.
type changeLog struct {
	logger *slog.Logger
	last   map[string]string
}

func newChangeLog(logger *slog.Logger) *changeLog {
	return &changeLog{logger: logger, last: map[string]string{}}
}

// log logs bad with err as the reason, or good if err is nil and good isn't
// empty, unless that is what it last heard about the same thing.
func (l *changeLog) log(what string, err error, bad, good string) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg == l.last[what] {
		return
	}
	l.last[what] = msg
	if err != nil {
		l.logger.Warn(bad, "reason", err)
	} else if good != "" {
		l.logger.Info(good)
	}
}
