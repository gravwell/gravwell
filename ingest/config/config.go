/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

// Package config provides a common base for Gravwell ingester config files.
// The ingester will typically need to extend the config struct to allow configuration of data sources.
// An ingester might implement something like the following:
//
//	type cfgType struct {
//		Global       config.IngestConfig
//		Listener     map[string]*lst
//		Preprocessor processors.ProcessorConfig
//	}
//
//	func GetConfig(path string) (*cfgType, error) {
//		var cr cfgType
//		if err := config.LoadConfigFile(&cr, path); err != nil {
//			return nil, err
//		}
//		if err := cr.Global.Verify(); err != nil {
//			return nil, err
//		}
//		// Verify and set UUID
//		if _, ok := cr.Global.IngesterUUID(); !ok {
//			id := uuid.New()
//			if err := cr.Global.SetIngesterUUID(id, path); err != nil {
//				return nil, err
//			}
//			if id2, ok := cr.Global.IngesterUUID(); !ok || id != id2 {
//				return nil, errors.New("Failed to set a new ingester UUID")
//			}
//		}
//		return c, nil
//	}
package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gravwell/gravwell/v4/ingest/entry"
	"github.com/gravwell/gravwell/v4/ingest/log"
	"github.com/gravwell/gravwell/v4/ingest/log/rotate"
	"github.com/gravwell/gravwell/v4/timegrinder"
)

const (
	defaultLogLevel = `ERROR`
	minThrottle     = (1024 * 1024) / 8
)

const (
	envSecret            string = `GRAVWELL_INGEST_SECRET`
	envLogLevel          string = `GRAVWELL_LOG_LEVEL`
	envClearTarget       string = `GRAVWELL_CLEARTEXT_TARGETS`
	envEncTarget         string = `GRAVWELL_ENCRYPTED_TARGETS`
	envPipeTarget        string = `GRAVWELL_PIPE_TARGETS`
	envCompressionTarget string = `GRAVWELL_ENABLE_COMPRESSION`
	envCacheMode         string = `GRAVWELL_CACHE_MODE`
	envCachePath         string = `GRAVWELL_CACHE_PATH`
	envMaxCache          string = `GRAVWELL_CACHE_SIZE`
	envDisableSelfIngest string = `GRAVWELL_DISABLE_SELF_INGEST`

	DefaultCleartextPort uint16 = 4023
	DefaultTLSPort       uint16 = 4024

	commentValue = `#`
	globalHeader = `[global]`
	headerStart  = `[`
	uuidParam    = `Ingester-UUID`

	CACHE_MODE_DEFAULT     = "always"
	CACHE_DEPTH_DEFAULT    = 128
	CACHE_SIZE_DEFAULT     = 1000
	MAX_ENTRY_SIZE_DEFAULT = int(entry.MaxDataSize) //1gb
)

var (
	ErrNoConnections              = errors.New("No connections specified")
	ErrMissingIngestSecret        = errors.New("Ingest-Secret value missing")
	ErrInvalidLogLevel            = errors.New("Invalid Log Level")
	ErrInvalidConnectionTimeout   = errors.New("Invalid connection timeout")
	ErrGlobalSectionNotFound      = errors.New("Global config section not found")
	ErrInvalidLineLocation        = errors.New("Invalid line location")
	ErrInvalidUpdateLineParameter = errors.New("Update line location does not contain the specified paramter")
)

type IngestConfig struct {
	IngestStreamConfig
	Ingester_Name              string   `json:",omitempty"`
	Ingest_Secret              string   `json:"-"` // DO NOT send this when marshalling
	Ingest_Secret_File         string   `json:"-"` // DO NOT send this when marshalling
	Connection_Timeout         string   `json:",omitempty"`
	Verify_Remote_Certificates bool     `json:"-"` //legacy, will be removed
	Insecure_Skip_TLS_Verify   bool     `json:",omitempty"`
	Cleartext_Backend_Target   []string `json:",omitempty"`
	Encrypted_Backend_Target   []string `json:",omitempty"`
	Pipe_Backend_Target        []string `json:",omitempty"`
	Log_Level                  string   `json:",omitempty"`
	Log_File                   string   `json:",omitempty"`
	Log_UDP_Target             string   `json:",omitempty"`
	Disable_Self_Ingest        bool     //do not ship logs via the gravwell tag
	Source_Override            string   `json:",omitempty"` // override normal source if desired
	Rate_Limit                 string   `json:",omitempty"`
	Ingester_UUID              string   `json:",omitempty"`
	Cache_Depth                int      `json:",omitempty"`
	Cache_Mode                 string   `json:",omitempty"`
	Ingest_Cache_Path          string   `json:",omitempty"`
	Max_Ingest_Cache           int      `json:",omitempty"`
	Log_Source_Override        string   `json:",omitempty"` // override log messages only
	Label                      string   `json:",omitempty"` //arbitrary label that can be attached to an ingester
	Disable_Multithreading     bool     //basically set GOMAXPROCS(1)
	Stats_Sample_Interval      string   `json:",omitempty"` // if set to > 0 duration then we periodically throw stats
	Timestamp_Max_Past_Delta   string   // if set to > 0 (e.g. "1h"), set TS of entries further than this in the past to now
	Timestamp_Max_Future_Delta string   // if set to > 0, set TS of entries further that this in the future to now.
	Max_Entry_Size             int      `json:",omitempty"`
}

type IngestStreamConfig struct {
	Enable_Compression bool `json:",omitempty"`
}

type TimeFormat struct {
	Format           string
	Regex            string
	Extraction_Regex string
}

type CustomTimeFormat map[string]*TimeFormat

func (ic *IngestConfig) loadDefaults() error {
	//arrange the logic to be secure by default or when there is ambiguity
	if ic.Verify_Remote_Certificates {
		ic.Insecure_Skip_TLS_Verify = false
	}
	//Ingest secret
	if err := LoadEnvVar(&ic.Ingest_Secret, envSecret, ``); err != nil {
		return err
	}
	//Log level
	if err := LoadEnvVar(&ic.Log_Level, envLogLevel, defaultLogLevel); err != nil {
		return err
	}
	//Cleartext targets
	if err := LoadEnvVar(&ic.Cleartext_Backend_Target, envClearTarget, nil); err != nil {
		return err
	}
	//Encrypted targets
	if err := LoadEnvVar(&ic.Encrypted_Backend_Target, envEncTarget, nil); err != nil {
		return err
	}
	//Pipe targets
	if err := LoadEnvVar(&ic.Pipe_Backend_Target, envPipeTarget, nil); err != nil {
		return err
	}
	//Compression
	if err := LoadEnvVar(&ic.Enable_Compression, envCompressionTarget, false); err != nil {
		return err
	}
	// Cache
	if err := LoadEnvVar(&ic.Cache_Mode, envCacheMode, nil); err != nil {
		return err
	}
	if err := LoadEnvVar(&ic.Ingest_Cache_Path, envCachePath, nil); err != nil {
		return err
	}
	if err := LoadEnvVar(&ic.Max_Ingest_Cache, envMaxCache, nil); err != nil {
		return err
	}
	if err := LoadEnvVar(&ic.Disable_Self_Ingest, envDisableSelfIngest, false); err != nil {
		return err
	}
	return nil
}

// Verify checks the configuration parameters of the IngestConfig, verifying
// that there is at least one indexer target, creating directories as necessary,
// and generally making sure values are sensible.
func (ic *IngestConfig) Verify() error {
	if err := ic.loadDefaults(); err != nil {
		return err
	}

	if ic.Ingester_UUID != `` {
		if _, err := uuid.Parse(ic.Ingester_UUID); err != nil {
			return fmt.Errorf("Malformed ingester UUID %v: %v", ic.Ingester_UUID, err)
		}
	}

	ic.Log_Level = strings.ToUpper(strings.TrimSpace(ic.Log_Level))
	if ic.Max_Ingest_Cache == 0 && len(ic.Ingest_Cache_Path) != 0 {
		ic.Max_Ingest_Cache = CACHE_SIZE_DEFAULT
	}
	if to, err := ic.parseTimeout(); err != nil || to < 0 {
		if err != nil {
			return err
		}
		return ErrInvalidConnectionTimeout
	}
	// we always use Ingest-Secret over Ingest-Secret-File.  If both are populated the direct reference is used
	if len(ic.Ingest_Secret) == 0 {
		//check if ic.Ingest_Secret_File is not empty
		if len(ic.Ingest_Secret_File) == 0 {
			return ErrMissingIngestSecret
		} else {
			if err := loadStringFromFile(ic.Ingest_Secret_File, &ic.Ingest_Secret); err != nil {
				return fmt.Errorf("Failed to load Ingest-Secret from Ingest-Secret-File %q %w", ic.Ingest_Secret_File, err)
			}
		}
	}
	// a blank target (e.g. "Cleartext-Backend-Target= #comment") would be dialed as tcp://:4023, so drop it
	ic.Cleartext_Backend_Target = dropBlankTargets(ic.Cleartext_Backend_Target)
	ic.Encrypted_Backend_Target = dropBlankTargets(ic.Encrypted_Backend_Target)
	ic.Pipe_Backend_Target = dropBlankTargets(ic.Pipe_Backend_Target)
	//ensure there is at least one target
	if (len(ic.Cleartext_Backend_Target) + len(ic.Encrypted_Backend_Target) + len(ic.Pipe_Backend_Target)) == 0 {
		return ErrNoConnections
	}

	//normalize the log level and check it
	if err := ic.checkLogLevel(); err != nil {
		return err
	}

	if ic.Log_UDP_Target != `` && ic.Log_File != `` {
		return errors.New("Log-File and Log-UDP-Target are mutually exclusive")
	}

	if ic.Log_UDP_Target != `` {
		//make sure we can do a valid host/port split and the port is > 0 and <= 0ffff
		if host, port, err := net.SplitHostPort(ic.Log_UDP_Target); err != nil {
			return fmt.Errorf("Invalid Log-UDP-Target %q %w", ic.Log_UDP_Target, err)
		} else if host == `` {
			return fmt.Errorf("Invalid Log-UDP-Target %q missing host", ic.Log_UDP_Target)
		} else if port == `` {
			return fmt.Errorf("Invalid Log-UDP-Target %q missing port", ic.Log_UDP_Target)
		} else if p, err := strconv.ParseUint(port, 10, 16); err != nil {
			return fmt.Errorf("Invalid Log-UDP-Target %q port %s is invalid %w", ic.Log_UDP_Target, port, err)
		} else if p <= 0 || p > 0xffff {
			return fmt.Errorf("Invalid Log-UDP-Target %q port %s is invalid", ic.Log_UDP_Target, port)
		}
	} else {
		// Make sure the log directory exists.
		logdir := filepath.Dir(ic.Log_File)
		fi, err := os.Stat(logdir)
		if err != nil {
			if os.IsNotExist(err) {
				//try to make the directory
				err = os.MkdirAll(logdir, 0700)
				if err != nil {
					return fmt.Errorf("Failed to create Log Directory %w", err)
				}
			} else {
				return fmt.Errorf("Failed to find Log Location %w", err)
			}
		} else if !fi.IsDir() {
			return errors.New("Log Location is not a directory")
		}
	}

	if ic.Source_Override != `` {
		if net.ParseIP(ic.Source_Override) == nil {
			return errors.New("Failed to parse Source_Override")
		}
	}
	if ic.Log_Source_Override != `` {
		if net.ParseIP(ic.Log_Source_Override) == nil {
			return errors.New("Failed to parse Log_Source_Override")
		}
	}

	// cache checks and defaults
	switch strings.ToLower(ic.Cache_Mode) {
	case "":
		ic.Cache_Mode = CACHE_MODE_DEFAULT
	case "always", "fail":
	default:
		return errors.New("Cache-Mode must be [always,fail]")
	}
	if ic.Cache_Depth == 0 {
		ic.Cache_Depth = CACHE_DEPTH_DEFAULT
	}
	// there are no defaults for the cache_size.

	//if Stats_Sample_Interval is populated, check that we can parse as a duration
	if ic.Stats_Sample_Interval != `` {
		if _, err := time.ParseDuration(ic.Stats_Sample_Interval); err != nil {
			return fmt.Errorf("invalid Stats-Sample-Interval %s %w", ic.Stats_Sample_Interval, err)
		}
	}

	if len(ic.Timestamp_Max_Past_Delta) > 0 {
		if _, err := time.ParseDuration(ic.Timestamp_Max_Past_Delta); err != nil {
			return fmt.Errorf("Could not parse Timestamp-Max-Past-Delta: %v", err)
		}
	}
	if len(ic.Timestamp_Max_Future_Delta) > 0 {
		if _, err := time.ParseDuration(ic.Timestamp_Max_Future_Delta); err != nil {
			return fmt.Errorf("Could not parse Timestamp-Max-Future-Delta: %v", err)
		}
	}

	if ic.Max_Entry_Size == 0 {
		ic.Max_Entry_Size = MAX_ENTRY_SIZE_DEFAULT
	} else if ic.Max_Entry_Size < 0 || ic.Max_Entry_Size > MAX_ENTRY_SIZE_DEFAULT {
		return fmt.Errorf("Invalid Max-Entry-Size %d", ic.Max_Entry_Size)
	}

	return nil
}

// Targets returns a list of indexer targets, including TCP, TLS, and Unix pipes.
// Each target will be prepended with the connection type, e.g.:
//
//	tcp://10.0.0.1:4023
func (ic *IngestConfig) Targets() ([]string, error) {
	var conns []string
	for _, v := range dropBlankTargets(ic.Cleartext_Backend_Target) {
		conns = append(conns, "tcp://"+AppendDefaultPort(v, DefaultCleartextPort))
	}
	for _, v := range dropBlankTargets(ic.Encrypted_Backend_Target) {
		conns = append(conns, "tls://"+AppendDefaultPort(v, DefaultTLSPort))
	}
	for _, v := range dropBlankTargets(ic.Pipe_Backend_Target) {
		conns = append(conns, "pipe://"+v)
	}
	if len(conns) == 0 {
		return nil, ErrNoConnections
	}
	return conns, nil
}

// dropBlankTargets returns targets with empty and whitespace-only entries removed.
func dropBlankTargets(targets []string) (r []string) {
	for _, v := range targets {
		if strings.TrimSpace(v) != `` {
			r = append(r, v)
		}
	}
	return
}

// InsecureSkipTLSVerification returns true if the Insecure-Skip-TLS-Verify
// config parameter was set.
func (ic *IngestConfig) InsecureSkipTLSVerification() bool {
	return ic.Insecure_Skip_TLS_Verify
}

// Timeout returns the timeout for an ingester connection to go live before
// giving up.
func (ic *IngestConfig) Timeout() time.Duration {
	if tos, _ := ic.parseTimeout(); tos > 0 {
		return tos
	}
	return 0
}

// Secret returns the value of the Ingest-Secret parameter, used to authenticate to the indexer.
func (ic *IngestConfig) Secret() string {
	return ic.Ingest_Secret
}

// LogLevel returns the specified log level for a given IngestConfig
func (ic *IngestConfig) LogLevel() string {
	return ic.Log_Level
}

func (ic *IngestConfig) AddLocalLogging(lg *log.Logger) {
	if lg == nil {
		return
	}
	//set the log level
	if ll := ic.LogLevel(); len(ll) > 0 {
		if err := lg.SetLevelString(ll); err != nil {
			lg.FatalCode(0, "invalid Log Level", log.KV("loglevel", ic.Log_Level), log.KVErr(err))
		}
	}
	if len(ic.Log_UDP_Target) > 0 {
		// get a UDP relay spun up and add it
		if r, err := log.NewUdpRelay(ic.Log_UDP_Target); err != nil {
			lg.FatalCode(0, "failed to open UDP writer", log.KV("target", ic.Log_UDP_Target), log.KVErr(err))
		} else if err = lg.AddWriter(r); err != nil {
			lg.Fatal("failed to add a writer", log.KVErr(err))
		}
	} else if len(ic.Log_File) > 0 {
		// attach a .log extension for everything but /dev/null, this is a special case
		// for when you want a file follower to recursively watch something like /opt/gravwell/log but you don't
		// want to go through the hassle of setting up exclusions.  So point the log file at dev null and just act like it didn't happen
		if ext := filepath.Ext(ic.Log_File); ext == `` && ic.Log_File != `/dev/null` {
			ic.Log_File = ic.Log_File + `.log`
		}
		if fout, err := rotate.Open(ic.Log_File, 0640); err != nil {
			lg.FatalCode(0, "failed to open log file", log.KV("path", ic.Log_File), log.KVErr(err))
		} else if err = lg.AddWriter(fout); err != nil {
			lg.Fatal("failed to add a writer", log.KVErr(err))
		}
	}
}

func (ic *IngestConfig) SelfIngest() bool {
	return !ic.Disable_Self_Ingest
}

func (ic *IngestConfig) checkLogLevel() error {
	if len(ic.Log_Level) == 0 {
		ic.Log_Level = defaultLogLevel
		return nil
	}
	_, err := log.LevelFromString(ic.Log_Level)
	if errors.Is(err, log.ErrInvalidLevel) {
		return ErrInvalidLogLevel // weird, but need to maintain the type of the error, someone might be checking it.
	}
	return err
}

func (ic *IngestConfig) parseTimeout() (time.Duration, error) {
	tos := strings.TrimSpace(ic.Connection_Timeout)
	if len(tos) == 0 {
		return 0, nil
	}
	return time.ParseDuration(tos)
}

// RateLimit returns the bandwidth limit, in bits per second, which
// should be applied to the indexer connection.
func (ic *IngestConfig) RateLimit() (bps int64, err error) {
	if ic.Rate_Limit == `` {
		return
	}
	bps, err = ParseRate(ic.Rate_Limit)
	if bps < minThrottle {
		err = errors.New("Ingest cannot be limited below 1mbit")
	}
	return
}

// returns whether the supplied uuid is all zeros
func zeroUUID(id uuid.UUID) bool {
	for _, v := range id {
		if v != 0 {
			return false
		}
	}
	return true
}

// IngesterUUID returns the UUID of this ingester, set with the `Ingester-UUID`
// parameter. If the UUID is not set, the UUID is invalid, or the UUID is all
// zeroes, the function will return ok = false. If the UUID is valid, it returns
// the UUID and ok = true.
func (ic *IngestConfig) IngesterUUID() (id uuid.UUID, ok bool) {
	if ic.Ingester_UUID == `` {
		return
	}
	var err error
	if id, err = uuid.Parse(ic.Ingester_UUID); err == nil {
		ok = true
	}
	if zeroUUID(id) {
		ok = false
	}
	return
}

func reloadContent(loc string) (content string, err error) {
	if loc == `` {
		err = errors.New("not loaded from file")
		return
	}
	var bts []byte
	bts, err = os.ReadFile(loc)
	content = string(bts)
	return
}

func (ic *IngestConfig) GetLogger() (l *log.Logger, err error) {
	var ll log.Level
	if ll, err = log.LevelFromString(ic.Log_Level); err != nil {
		return
	}
	if ic.Log_UDP_Target != `` {
		l, err = log.NewUDPLogger(ic.Log_UDP_Target)
	} else if ic.Log_File != `` {
		l, err = log.NewFile(ic.Log_File)
	} else {
		l = log.NewDiscardLogger()
	}
	if err == nil {
		err = l.SetLevel(ll)
	}
	return
}

func (ic *IngestConfig) StatsSampleInterval() (dur time.Duration) {
	if ic == nil || ic.Stats_Sample_Interval == `` {
		return // disabled, no duration
	}
	var err error
	if dur, err = time.ParseDuration(ic.Stats_Sample_Interval); err != nil {
		// bad parses are just zero, validate should prevent this though
		dur = 0
	}
	return
}

// GlobalTimestampWindow returns timegrinder.TimestampWindow derived
// from the values of the `Timestamp-Max-Past-Delta` and
// `Timestamp-Max-Future-Delta` values. It normalizes to positive
// durations if necessary.
func (ic *IngestConfig) GlobalTimestampWindow() (w timegrinder.TimestampWindow, err error) {
	if len(ic.Timestamp_Max_Past_Delta) > 0 {
		if w.MaxPastDelta, err = time.ParseDuration(ic.Timestamp_Max_Past_Delta); err != nil {
			return
		}
	}
	if len(ic.Timestamp_Max_Future_Delta) > 0 {
		if w.MaxFutureDelta, err = time.ParseDuration(ic.Timestamp_Max_Future_Delta); err != nil {
			return
		}
	}
	if w.MaxPastDelta < 0 {
		w.MaxPastDelta = w.MaxPastDelta * -1
	}
	if w.MaxFutureDelta < 0 {
		w.MaxFutureDelta = w.MaxFutureDelta * -1
	}
	return
}

func writeFull(w io.Writer, b []byte) error {
	var written int
	for written < len(b) {
		if n, err := w.Write(b[written:]); err != nil {
			return err
		} else if n == 0 {
			return errors.New("empty write")
		} else {
			written += n
		}
	}
	return nil
}

func (ctf CustomTimeFormat) Validate() (err error) {
	if len(ctf) == 0 {
		return
	}
	for k, v := range ctf {
		if v == nil {
			continue
		}
		cf := timegrinder.CustomFormat{
			Name:             k,
			Format:           v.Format,
			Regex:            v.Regex,
			Extraction_Regex: v.Extraction_Regex,
		}
		if err = cf.Validate(); err != nil {
			return
		}
	}
	return
}

func (ctf CustomTimeFormat) LoadFormats(tg *timegrinder.TimeGrinder) (err error) {
	if len(ctf) == 0 {
		return
	} else if err = ctf.Validate(); err != nil {
		return
	}
	for k, v := range ctf {
		var p timegrinder.Processor
		if v == nil {
			continue
		}
		cf := timegrinder.CustomFormat{
			Name:             k,
			Format:           v.Format,
			Regex:            v.Regex,
			Extraction_Regex: v.Extraction_Regex,
		}
		if p, err = timegrinder.NewCustomProcessor(cf); err != nil {
			return
		} else if _, err = tg.AddProcessor(p); err != nil {
			return
		}
	}
	return
}
