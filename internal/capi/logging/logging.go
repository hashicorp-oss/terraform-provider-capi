// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

// Package logging is the engine's logging contract: a leveled, structured
// Logger that takes the context of the call, so the provider can route the
// engine's progress through terraform-plugin-log (a tflog subsystem with
// the resource, cluster and phase as fields) while the engine's own
// packages and their tests stay free of it. Nop is the default everywhere,
// so no engine code checks for a nil logger; Std adapts a standard logger,
// writing each line with its level first ([INFO] ...), which is how
// go-plugin infers the level of a line a provider writes to stderr.
package logging

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
)

// Field is one key/value pair of a log line.
type Field struct {
	Key   string
	Value any
}

// F is a Field.
func F(key string, value any) Field { return Field{Key: key, Value: value} }

// Logger is what the engine logs through. Debug is detail (polling, each
// step of a session), Info is progress worth reading at TF_LOG=INFO (a
// phase reached, a clusterctl init or move, a boot attempt, an ISO built
// or served, an addon installed), Warn is something that went wrong and was
// tolerated.
type Logger interface {
	Debug(ctx context.Context, msg string, fields ...Field)
	Info(ctx context.Context, msg string, fields ...Field)
	Warn(ctx context.Context, msg string, fields ...Field)
	// With returns a Logger that adds fields to every line.
	With(fields ...Field) Logger
}

// Nop is a Logger that discards everything: the default.
func Nop() Logger { return nop{} }

type nop struct{}

func (nop) Debug(context.Context, string, ...Field) {}
func (nop) Info(context.Context, string, ...Field)  {}
func (nop) Warn(context.Context, string, ...Field)  {}
func (n nop) With(...Field) Logger                  { return n }

// Std adapts a standard logger: one line per call, the level first, then
// the message and the fields as key=value, sorted.
func Std(l *log.Logger) Logger { return &std{l: l} }

type std struct {
	l      *log.Logger
	fields []Field
}

func (s *std) Debug(_ context.Context, msg string, fields ...Field) { s.line("DEBUG", msg, fields) }
func (s *std) Info(_ context.Context, msg string, fields ...Field)  { s.line("INFO", msg, fields) }
func (s *std) Warn(_ context.Context, msg string, fields ...Field)  { s.line("WARN", msg, fields) }

func (s *std) With(fields ...Field) Logger {
	return &std{l: s.l, fields: append(append([]Field{}, s.fields...), fields...)}
}

func (s *std) line(level, msg string, fields []Field) {
	s.l.Printf("[%s] %s%s", level, msg, Format(append(append([]Field{}, s.fields...), fields...)))
}

// Format renders fields as " k=v k=v", sorted by key, for a text line.
func Format(fields []Field) string {
	if len(fields) == 0 {
		return ""
	}
	sorted := append([]Field{}, fields...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
	var b strings.Builder
	for _, f := range sorted {
		fmt.Fprintf(&b, " %s=%v", f.Key, f.Value)
	}
	return b.String()
}

// Map renders fields as a map, for a structured sink.
func Map(fields []Field) map[string]any {
	if len(fields) == 0 {
		return nil
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		out[f.Key] = f.Value
	}
	return out
}
