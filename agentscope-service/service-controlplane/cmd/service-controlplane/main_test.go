/*
 * Copyright 2024-2026 the original author or authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *      http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

// Full projection samples are V(1); load tests must be able to enable them
// without changing the default production log level.
func TestZapLogLevelFlagEnablesFullProjectionSamples(t *testing.T) {
	var out bytes.Buffer
	opts := zap.Options{DestWriter: &out}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	opts.BindFlags(fs)
	if err := fs.Parse([]string{"--zap-log-level=debug"}); err != nil {
		t.Fatal(err)
	}
	zap.New(zap.UseFlagOptions(&opts)).V(1).Info("public session projection")
	if !strings.Contains(out.String(), "public session projection") {
		t.Fatalf("V(1) sample dropped with --zap-log-level=debug: %q", out.String())
	}

	out.Reset()
	info := zap.Options{DestWriter: &out}
	info.BindFlags(flag.NewFlagSet("test", flag.ContinueOnError))
	zap.New(zap.UseFlagOptions(&info)).V(1).Info("public session projection")
	if out.Len() != 0 {
		t.Fatalf("default log level must drop full samples: %q", out.String())
	}
}
