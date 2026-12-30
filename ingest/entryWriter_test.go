/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

//TODO TESTING - write some tests that screw up the ids and force a resend

package ingest

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/gravwell/gravwell/v4/ingest/entry"
)

const (
	PIPE_LOCATION    string = "/tmp/gravwell.comms"
	SMALL_WRITES     int    = 10
	THROTTLE_WRITES  int    = 100
	BENCHMARK_WRITES int    = 250000
	ENTRY_PAD_SIZE   int    = 1024 * 4
	ENTRY_MIN_SIZE   int    = 64
	ENTRY_MAX_SIZE   int    = 512
)

var (
	entryPad []byte
	entIp    net.IP
)

func init() {
	err := cleanup()
	if err != nil {
		fmt.Printf("Failed to clean up pre-run: \"%s\"\n", err.Error())
		os.Exit(-1)
	}
	entryPad = make([]byte, ENTRY_PAD_SIZE)
	for i := range ENTRY_PAD_SIZE {
		entryPad[i] = byte(rand.Intn(0xff))
	}
	//rand.Seed(0xBEEF3)
	entIp = net.ParseIP("127.0.0.1")

	runtime.GOMAXPROCS(2)
}

func TestInit(t *testing.T) {
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	lst, cli, srv, err := getConnections()
	if err != nil {
		t.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		t.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		t.Fatal(err)
	}

	if err := etCli.Close(); err != nil {
		t.Fatal(err)
	}
	if err := etSrv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := closeConnections(cli, srv); err != nil {
		t.Fatal(err)
	}
	lst.Close()
}

// if failAfter is greater than 0, the dittoreader will return a nack after that many entries are read
func dittoreader(et *EntryReader, expected int, failAfter int, errChan chan error) {
	var count int
feederLoop:
	for count < expected {
		_, err := et.Read()
		if err != nil {
			if err == io.EOF {
				break feederLoop
			} else if err == ErrPendingDittoBlock {
				// Handle the ditto block
				ents, err := et.GetPendingDittoBlock()
				if err != nil {
					errChan <- err
					return
				}
				count += len(ents)
				if failAfter > 0 && count >= failAfter {
					errChan <- et.NackDittoBlock()
					return
				}
				if err := et.AckDittoBlock(); err != nil {
					errChan <- err
					return
				}
			} else {
				errChan <- err
				return
			}
		}
	}
	if count < expected {
		// we got an eof before we were done
		errChan <- fmt.Errorf("expected %v entries, got %v", expected, count)
		return
	}
	errChan <- nil
}

func TestDittoWrite(t *testing.T) {
	var totalBytes uint64
	var ents [](entry.Entry)
	var entsIndex int

	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		t.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		t.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		t.Fatal(err)
	}
	etCli.serverVersion = VERSION

	ents = make([](entry.Entry), etCli.OptimalBatchWriteSize())
	entsIndex = 0
	count := 100000
	go dittoreader(etSrv, count, 0, errChan)

	for range count {
		ent := makeEntry()
		if ent == nil {
			t.Fatal("got a nil entry")
		}
		totalBytes += ent.Size()
		//check if we need to throw a batch
		if entsIndex >= cap(ents) {
			if err := etCli.WriteDittoBlock(ents[0:entsIndex]); err != nil {
				t.Fatal(err)
			}
			entsIndex = 0
		}
		ents[entsIndex] = *ent
		entsIndex++
	}
	if entsIndex > 0 {
		if err := etCli.WriteDittoBlock(ents[0:entsIndex]); err != nil {
			t.Fatal(err)
		}
	}

	if err = etCli.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-errChan; err != nil {
		t.Fatal(err)
	}

	if err = etSrv.Close(); err != nil {
		t.Fatal(err)
	}

	err = closeConnections(cli, srv)
	if err != nil {
		t.Fatal(err)
	}
	lst.Close()
}

func TestDittoWriteFail(t *testing.T) {
	var totalBytes uint64
	var ents [](entry.Entry)
	var entsIndex int

	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		t.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		t.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		t.Fatal(err)
	}
	etCli.serverVersion = VERSION

	ents = make([](entry.Entry), etCli.OptimalBatchWriteSize())
	entsIndex = 0
	count := 100000
	errThresh := count / 2 // when we expect to see an error
	go dittoreader(etSrv, count, errThresh, errChan)

	for i := range count {
		ent := makeEntry()
		if ent == nil {
			t.Fatal("got a nil entry")
		}
		totalBytes += ent.Size()
		//check if we need to throw a batch
		if entsIndex >= cap(ents) {
			if err := etCli.WriteDittoBlock(ents[0:entsIndex]); err != nil {
				if i >= errThresh {
					entsIndex = 0
					// This is good! We expected an error
					break
				}
				t.Fatal(err)
			}
			entsIndex = 0
			// If we get over our expected error threshold and there's no error,
			// that's a problem
			if i >= errThresh {
				t.Fatalf("No error after %d entries (threshold = %d)", i, errThresh)
			}
		}
		ents[entsIndex] = *ent
		entsIndex++
	}
	if entsIndex > 0 {
		if err := etCli.WriteDittoBlock(ents[0:entsIndex]); err != nil {
			t.Fatal(err)
		}
	}

	if err = etCli.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-errChan; err != nil {
		t.Fatalf("entry reader error: %v", err)
	}

	if err = etSrv.Close(); err != nil {
		t.Fatal(err)
	}

	err = closeConnections(cli, srv)
	if err != nil {
		t.Fatal(err)
	}
	lst.Close()
}

func TestSingleRead(t *testing.T) {
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	performCycles(t, 1)
}

func TestSmallRead(t *testing.T) {
	err := cleanup()
	if err != nil {
		t.Fatal(err)
	}
	performCycles(t, SMALL_WRITES)
}

func TestSmallBatch(t *testing.T) {
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	performBatchCycles(t, SMALL_WRITES)
}

func TestThrottled(t *testing.T) {
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	performThrottleCycles(t, THROTTLE_WRITES)
}

func TestWriterOutstandingMismatch(t *testing.T) {
	wtrCfg := EntryReaderWriterConfig{
		OutstandingEntryCount: 2,
		BufferSize:            64 * 1024,
		//Timeout:               time.Second * 2,
		Timeout: 50 * time.Millisecond,
	}
	rdrCfg := EntryReaderWriterConfig{
		OutstandingEntryCount: 256,
		BufferSize:            16 * 1024,
		Timeout:               time.Second * 2,
	}
	outstandingMismatchCycle(rdrCfg, wtrCfg, 16, 16, t)
	outstandingMismatchCycle(rdrCfg, wtrCfg, 32, 4, t)
	outstandingMismatchCycle(rdrCfg, wtrCfg, 16, 8, t)
}

func TestReaderOutstandingMismatch(t *testing.T) {
	wtrCfg := EntryReaderWriterConfig{
		OutstandingEntryCount: 256,
		BufferSize:            16 * 1024,
		Timeout:               time.Second * 2,
	}
	rdrCfg := EntryReaderWriterConfig{
		OutstandingEntryCount: 16,
		BufferSize:            64 * 1024,
		Timeout:               time.Second * 2,
	}
	outstandingMismatchCycle(rdrCfg, wtrCfg, 64, 64, t)
	outstandingMismatchCycle(rdrCfg, wtrCfg, 32, 4, t)
	outstandingMismatchCycle(rdrCfg, wtrCfg, 64, 32, t)
}

// TestConfigureStreamRace exercises the data race reported in issue #1502:
// EntryReader.ConfigureStream writes the StreamConfiguration response to
// er.bAckWriter while the ackRoutine (started via Start) may be concurrently
// writing acks/keepalives to the same writer.
func TestConfigureStreamRace(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close() //EntryReader.Close does not close the underlying connection

	cfg := EntryReaderWriterConfig{
		Conn:                  srv,
		OutstandingEntryCount: 64,
		BufferSize:            minBufferSize,
		Timeout:               time.Second,
	}
	er, err := NewEntryReaderEx(cfg)
	if err != nil {
		t.Fatal(err)
	}
	er.setIngesterAPIVersion(MINIMUM_DYN_CONFIG_VERSION)

	//client side just discards everything the reader sends (acks, keepalives, config response)
	go io.Copy(io.Discard, cli)

	if err := er.Start(); err != nil {
		t.Fatal(err)
	}

	//hammer the ack routine with throttle commands so it is actively writing
	//to the ack writer while ConfigureStream performs its exchange
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				if err := er.SendThrottle(time.Millisecond); err != nil {
					return
				}
			}
		}
	})

	//client sends a stream configuration request
	wErrCh := make(chan error, 1)
	go func() {
		sc := StreamConfiguration{Compression: CompressNone}
		wErrCh <- sc.Write(cli)
	}()

	if err := er.ConfigureStream(); err != nil {
		t.Fatal(err)
	}
	if err := <-wErrCh; err != nil {
		t.Fatalf("client failed to write StreamConfiguration: %v", err)
	}

	close(done)
	wg.Wait()
	if err := er.Close(); err != nil {
		t.Fatal(err)
	}
}

// identRounds is how many identification blocks the fake ingester throws at
// SetupConnection, we want enough to keep the setup loop busy while the pollers spin
const identRounds = 512

// TestIngesterInfoRace exercises the data race reported in issue #2731:
// EntryReader.SetupConnection populates igName/igVersion/igUUID while an outside
// goroutine polls GetIngesterInfo to build ingest stats.  An unguarded read can tear
// a string header and hand back a nil data pointer with a non-zero length, which does
// not fault here, it faults later in whatever encodes the value.
func TestIngesterInfoRace(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close() //EntryReader.Close does not close the underlying connection

	er, err := NewEntryReaderEx(EntryReaderWriterConfig{
		Conn:                  srv,
		OutstandingEntryCount: 64,
		BufferSize:            minBufferSize,
		Timeout:               time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	//client side just discards everything the reader sends back
	go io.Copy(io.Discard, cli)

	if err = er.Start(); err != nil {
		t.Fatal(err)
	}

	//feed identification blocks with names of differing length, a torn read then
	//picks up a pointer and a length that do not belong to each other
	go func() {
		for i := range identRounds {
			nm := strings.Repeat(`ingester`, 1+(i%16))
			if err := writeIdentBlock(cli, nm, nm+`-version`, nm+`-uuid`); err != nil {
				return
			}
			if err := writeAPIVersionBlock(cli, VERSION); err != nil {
				return
			}
		}
		//anything the setup loop does not recognize terminates it cleanly
		cli.Write(NEW_ENTRY_MAGIC.Buff())
	}()

	//hammer the accessors while SetupConnection is writing them
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				//concatenating forces the string bytes to actually be read, a torn
				//header faults on the copy rather than silently sliding past
				name, version, id := er.GetIngesterInfo()
				_ = name + version + id
				_ = er.GetIngesterAPIVersion()
				_ = er.GetIngesterState()
			}
		})
	}

	err = er.SetupConnection()
	close(done)
	wg.Wait()
	if err != nil && err != io.EOF {
		t.Fatalf("SetupConnection failed: %v", err)
	}

	//make sure we actually exercised the thing rather than bailing on the first read
	name, version, id := er.GetIngesterInfo()
	if name == `` || version == `` || id == `` {
		t.Fatalf("ingester info was never populated: %q %q %q", name, version, id)
	}
	if v := er.GetIngesterAPIVersion(); v != VERSION {
		t.Fatalf("ingester API version is %d, want %d", v, VERSION)
	}
}

// newSetupReader returns a started EntryReader and the ingester side of its connection,
// the caller has to consume whatever the reader sends back.
func newSetupReader(t *testing.T) (er *EntryReader, cli net.Conn) {
	t.Helper()
	cli, srv := net.Pipe()
	er, err := NewEntryReaderEx(EntryReaderWriterConfig{
		Conn:                  srv,
		OutstandingEntryCount: 64,
		BufferSize:            minBufferSize,
		Timeout:               time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = er.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		er.Close() //stops the ack routine, but leaves the connection open
		srv.Close()
		cli.Close()
	})
	return
}

// TestIngesterInfoMaxSize makes sure identification strings are accepted right up to the limit.
func TestIngesterInfoMaxSize(t *testing.T) {
	er, cli := newSetupReader(t)
	go io.Copy(io.Discard, cli)
	name := strings.Repeat(`n`, int(maxIngesterInfoSize))
	version := strings.Repeat(`v`, int(maxIngesterInfoSize))
	id := strings.Repeat(`u`, int(maxIngesterInfoSize))
	go func() {
		if err := writeIdentBlock(cli, name, version, id); err == nil {
			cli.Write(NEW_ENTRY_MAGIC.Buff()) //ends the setup loop
		}
	}()
	if err := er.SetupConnection(); err != nil {
		t.Fatalf("SetupConnection failed: %v", err)
	}
	if n, v, u := er.GetIngesterInfo(); n != name || v != version || u != id {
		t.Fatalf("bad ingester info: got lengths %d %d %d", len(n), len(v), len(u))
	}
}

// TestIngesterInfoOversized makes sure an identification string over the limit is
// refused based on its length alone, the string itself is never sent.
func TestIngesterInfoOversized(t *testing.T) {
	for i, field := range []string{`name`, `version`, `uuid`} {
		t.Run(field, func(t *testing.T) {
			er, cli := newSetupReader(t)
			go io.Copy(io.Discard, cli)
			buff := ID_MAGIC.Buff()
			for range i {
				buff = append(buff, 1, 0, 0, 0, 'x') //valid values for the preceding fields
			}
			buff = binary.LittleEndian.AppendUint32(buff, maxIngesterInfoSize+1)
			go cli.Write(buff)
			if err := er.SetupConnection(); !errors.Is(err, ErrOversizedIdentity) {
				t.Fatalf("expected %v, got %v", ErrOversizedIdentity, err)
			}
			if n, v, u := er.GetIngesterInfo(); n != `` || v != `` || u != `` {
				t.Fatalf("ingester info set from a refused block: %q %q %q", n, v, u)
			}
		})
	}
}

// identityLimitTests are the identities that the sending side has to accept or refuse.
var identityLimitTests = []struct {
	field             string
	name, version, id string
	want              error
}{
	{`limit`, strings.Repeat(`n`, int(maxIngesterInfoSize)), strings.Repeat(`v`, int(maxIngesterInfoSize)), uuid.Nil.String(), nil},
	{`name`, strings.Repeat(`n`, int(maxIngesterInfoSize)+1), `v`, uuid.Nil.String(), ErrOversizedIdentity},
	{`version`, `n`, strings.Repeat(`v`, int(maxIngesterInfoSize)+1), uuid.Nil.String(), ErrOversizedIdentity},
	{`uuid`, `n`, `v`, strings.Repeat(`u`, int(maxIngesterInfoSize)+1), ErrOversizedIdentity},
}

// TestMuxerIdentityLimit makes sure an identity that no indexer will accept is refused
// when the muxer is created, rather than failing on every connection attempt.
func TestMuxerIdentityLimit(t *testing.T) {
	for _, tc := range identityLimitTests {
		t.Run(tc.field, func(t *testing.T) {
			//never started, so nothing tries to connect
			if _, err := NewUniformMuxer(UniformMuxerConfig{
				Destinations:    []string{`tcp://127.0.0.1:4023`},
				Tags:            []string{`test`},
				Auth:            `test`,
				IngesterName:    tc.name,
				IngesterVersion: tc.version,
				IngesterUUID:    tc.id,
			}); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

// TestIdentifyIngesterLimit makes sure the writer refuses an oversized identity
// itself, the reader must never see any of it.
func TestIdentifyIngesterLimit(t *testing.T) {
	for _, tc := range identityLimitTests {
		t.Run(tc.field, func(t *testing.T) {
			er, cli := newSetupReader(t)
			ew, err := NewEntryWriter(cli)
			if err != nil {
				t.Fatal(err)
			}
			ew.serverVersion = VERSION
			done := make(chan error, 1)
			go func() {
				err := er.SetupConnection()
				er.conn.Close() //callers hang up when setup fails
				done <- err
			}()
			if err = ew.IdentifyIngester(tc.name, tc.version, tc.id); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			cli.Close()
			if err = <-done; !errors.Is(err, io.EOF) {
				t.Fatalf("reader should only see the connection close, got %v", err)
			}
			var name, version, id string
			if tc.want == nil {
				name, version, id = tc.name, tc.version, tc.id
			}
			if n, v, u := er.GetIngesterInfo(); n != name || v != version || u != id {
				t.Fatalf("bad ingester info: got lengths %d %d %d", len(n), len(v), len(u))
			}
		})
	}
}

// writeIdentBlock plays the ingester side of the ID_MAGIC exchange, see
// EntryWriter.IdentifyIngester for the authoritative encoding.
func writeIdentBlock(w io.Writer, name, version, id string) error {
	buff := ID_MAGIC.Buff()
	for _, v := range []string{name, version, id} {
		b := make([]byte, 4+len(v))
		binary.LittleEndian.PutUint32(b, uint32(len(v)))
		copy(b[4:], v)
		buff = append(buff, b...)
	}
	_, err := w.Write(buff)
	return err
}

// writeAPIVersionBlock plays the ingester side of the API_VER_MAGIC exchange.
func writeAPIVersionBlock(w io.Writer, v uint16) error {
	buff := append(API_VER_MAGIC.Buff(), 0, 0)
	binary.LittleEndian.PutUint16(buff[4:], v)
	_, err := w.Write(buff)
	return err
}

func outstandingMismatchCycle(rdrCfg, wtrCfg EntryReaderWriterConfig, count, segments int, t *testing.T) {
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	var totalBytes uint64
	var seg int
	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		t.Fatal(err)
	}
	wtrCfg.Conn = cli
	rdrCfg.Conn = srv

	etSrv, err := NewEntryReaderEx(rdrCfg)
	if err != nil {
		t.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriterEx(wtrCfg)
	if err != nil {
		t.Fatal(err)
	}
	go reader(etSrv, count, segments, errChan)
	for range count {
		ent := makeEntry()
		if ent == nil {
			t.Fatal("got a nil entry")
		}
		totalBytes += ent.Size()
		if err = etCli.Write(ent); err != nil {
			t.Fatal(err)
		}
		seg++
		if seg == segments {
			time.Sleep(90 * time.Millisecond)
			seg = 0
		}
	}
	if err = etCli.ForceAck(); err != nil {
		t.Fatal(err)
	}
	if err = etCli.Ping(); err != nil {
		t.Fatal(err)
	}
	if err = etCli.Close(); err != nil {
		t.Fatal(err)
	}
	//get the response from the reader
	if err = <-errChan; err != nil {
		t.Fatal(err)
	}
	if err = etSrv.Close(); err != nil {
		t.Fatal(err)
	}
	if err = closeConnections(cli, srv); err != nil {
		t.Fatal(err)
	}
	lst.Close()
}

func TestCleanup(t *testing.T) {
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
}

func performThrottleCycles(t *testing.T, count int) (time.Duration, uint64) {
	return performReaderCycles(t, count, 10)
}

func performCycles(t *testing.T, count int) (time.Duration, uint64) {
	return performReaderCycles(t, count, 0xffffffff)
}

func performReaderCycles(t *testing.T, count, segments int) (time.Duration, uint64) {
	var dur time.Duration
	var totalBytes uint64
	var seg int
	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		t.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		t.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	go reader(etSrv, count, segments, errChan)
	for i := range count {
		ent := makeEntry()
		if ent == nil {
			t.Fatal("got a nil entry")
		}
		// if an even number > 0 attach up to 128 entries
		if i > 0 && (i%2) == 0 {
			if err = attachEVs(ent, i%128); err != nil {
				t.Fatal("Failed to attache EVs", err)
			}
		}
		totalBytes += ent.Size()
		if err = etCli.Write(ent); err != nil {
			t.Fatal(err)
		}
		seg++
		if seg == segments {
			time.Sleep(90 * time.Millisecond)
			seg = 0
		}
	}
	if err = etCli.ForceAck(); err != nil {
		t.Fatal(err)
	}
	if err = etCli.Ping(); err != nil {
		t.Fatal(err)
	}
	if err = etCli.Close(); err != nil {
		t.Fatal(err)
	}
	//get the response from the reader
	if err = <-errChan; err != nil {
		t.Fatal(err)
	}
	if err = etSrv.Close(); err != nil {
		t.Fatal(err)
	}
	dur = time.Since(start)
	if err = closeConnections(cli, srv); err != nil {
		t.Fatal(err)
	}
	lst.Close()
	return dur, totalBytes
}

func performBatchCycles(t *testing.T, count int) (time.Duration, uint64) {
	var dur time.Duration
	var totalBytes uint64
	var ents [](*entry.Entry)
	var entsIndex int

	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		t.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		t.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		t.Fatal(err)
	}
	ents = make([](*entry.Entry), etCli.OptimalBatchWriteSize())
	entsIndex = 0
	go reader(etSrv, count, 0xffffffff, errChan)

	start := time.Now()
	for range count {
		ent := makeEntry()
		if ent == nil {
			t.Fatal("got a nil entry")
		}
		totalBytes += ent.Size()
		//check if we need to throw a batch
		if entsIndex >= cap(ents) {
			if n, err := etCli.WriteBatch(ents[0:entsIndex]); err != nil {
				t.Fatal(err)
			} else if n != entsIndex {
				t.Fatal("failed to write all entries")
			}
			entsIndex = 0
		}
		ents[entsIndex] = ent
		entsIndex++
	}
	if entsIndex > 0 {
		if n, err := etCli.WriteBatch(ents[0:entsIndex]); err != nil {
			t.Fatal(err)
		} else if n != entsIndex {
			t.Fatal("failed two write full batch")
		}
	}

	if err = etCli.ForceAck(); err != nil {
		t.Fatal(err)
	}
	if err = etCli.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-errChan; err != nil {
		t.Fatal(err)
	}

	if err = etSrv.Close(); err != nil {
		t.Fatal(err)
	}

	dur = time.Since(start)

	err = closeConnections(cli, srv)
	if err != nil {
		t.Fatal(err)
	}
	lst.Close()
	return dur, totalBytes
}

func BenchmarkSingle(b *testing.B) {
	var totalBytes uint64

	//initialize the system
	b.StopTimer()
	if err := cleanup(); err != nil {
		b.Fatal(err)
	}
	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		b.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		b.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		b.Fatal(err)
	}
	etCli.serverVersion = VERSION

	go reader(etSrv, b.N, 0xffffffff, errChan)
	b.StartTimer() //done with initialization

	//actually perform benchmark
	for i := 0; i < b.N; i++ {
		ent := makeEntry()
		if ent == nil {
			b.Fatal("got a nil entry")
		}
		totalBytes += ent.Size()
		if err = etCli.Write(ent); err != nil {
			b.Fatal(err)
		}
	}
	if err = etCli.Close(); err != nil {
		b.Fatal(err)
	}
	if err = <-errChan; err != nil {
		b.Fatal(err)
	}
	//We HAVE to close the server side first (reader) or the client will block on close()
	//waiting for confirmations from the reader that are buffered and not flushed yet
	//but if we close the server (reader) first it will force out the confirmations
	//and the client won't block.
	if err = etSrv.Close(); err != nil {
		b.Fatal(err)
	}
	if err = closeConnections(cli, srv); err != nil {
		b.Fatal(err)
	}
	lst.Close()

	b.StopTimer()
	if err = cleanup(); err != nil {
		b.Fatal(err)
	}
	b.StartTimer()
}

func BenchmarkBatch(b *testing.B) {
	var totalBytes uint64

	//initialize the system
	b.StopTimer()
	if err := cleanup(); err != nil {
		b.Fatal(err)
	}
	errChan := make(chan error)
	lst, cli, srv, err := getConnections()
	if err != nil {
		b.Fatal(err)
	}

	etSrv, err := NewEntryReader(srv)
	if err != nil {
		b.Fatal(err)
	}
	etSrv.Start()

	etCli, err := NewEntryWriter(cli)
	if err != nil {
		b.Fatal(err)
	}
	ents := make([](*entry.Entry), etCli.OptimalBatchWriteSize())
	entsIndex := 0
	go reader(etSrv, b.N, 0xffffffff, errChan)
	b.StartTimer()

	//perform actual benchmark
	for i := 0; i < b.N; i++ {
		ent := makeEntry()
		if ent == nil {
			b.Fatal("got a nil entry")
		}
		totalBytes += ent.Size()
		//check if we need to throw a batch
		if entsIndex >= cap(ents) {
			if _, err = etCli.WriteBatch(ents[0:entsIndex]); err != nil {
				b.Fatal(err)
			}
			entsIndex = 0
		}
		ents[entsIndex] = ent
		entsIndex++
	}
	if entsIndex > 0 {
		if _, err = etCli.WriteBatch(ents[0:entsIndex]); err != nil {
			b.Fatal(err)
		}
	}
	if err := etCli.Close(); err != nil {
		b.Fatal(err)
	}
	if err = <-errChan; err != nil {
		b.Fatal(err)
	}

	//We HAVE to close the server side first (reader) or the client will block on close()
	//waiting for confirmations from the reader that are buffered and not flushed yet
	//but if we close the server (reader) first it will force out the confirmations
	//and the client won't block.
	if err := etSrv.Close(); err != nil {
		b.Fatal(err)
	}
	if err := closeConnections(cli, srv); err != nil {
		b.Fatal(err)
	}
	lst.Close()

	b.StopTimer()
	if err := cleanup(); err != nil {
		b.Fatal(err)
	}
	b.StartTimer()
}

func cleanup() error {
	err := os.Remove(PIPE_LOCATION)
	if err != nil && !strings.Contains(err.Error(), "no such file") {
		return err
	}
	return nil
}

func tailFuckery(c chan net.Conn) {
	if rec := recover(); rec != nil {
		c <- nil
	}
}

func getCliConn(outChan chan net.Conn) {
	defer tailFuckery(outChan)
	conn, err := net.Dial("unix", PIPE_LOCATION)
	if err != nil {
		outChan <- nil
	}
	outChan <- conn
}

func getSrvConn(lst *net.Listener, outChan chan net.Conn) {
	defer tailFuckery(outChan)
	if lst == nil {
		outChan <- nil
		return
	}
	conn, err := (*lst).Accept()
	if err != nil {
		outChan <- nil
		return
	}
	outChan <- conn
}

func getConnections() (net.Listener, net.Conn, net.Conn, error) {
	srvChan := make(chan net.Conn)
	cliChan := make(chan net.Conn)
	lst, err := net.Listen("unix", PIPE_LOCATION)
	if err != nil {
		return nil, nil, nil, err
	}
	go getSrvConn(&lst, srvChan)
	time.Sleep(10 * time.Millisecond)

	go getCliConn(cliChan)
	cli := <-cliChan
	srv := <-srvChan
	if cli == nil || srv == nil {
		if cli == nil {
			cli.Close()
		}
		if srv == nil {
			srv.Close()
		}
		return nil, nil, nil, errors.New("Connections failed")
	}
	return lst, cli, srv, nil
}

func closeConnections(cli, srv net.Conn) error {
	if cli != nil {
		cli.Close()
	}
	if srv != nil {
		srv.Close()
	}
	return nil
}

func reader(et *EntryReader, count, seg int, errChan chan error) {
	var cntRead int
	var segRead int
feederLoop:
	for {
		ent, err := et.Read()
		if err != nil {
			if err == io.EOF {
				break feederLoop
			}
			errChan <- err
			return
		}
		segRead++
		if segRead == seg {
			if err = et.SendThrottle(100 * time.Millisecond); err != nil {
				errChan <- err
				return
			}
			segRead = 0
		}
		if ent == nil {
			errChan <- errors.New("Got nil entry")
			return
		}
		cntRead++
	}
	if cntRead != count {
		errChan <- fmt.Errorf("read count invalid: %d != %d", cntRead, count)
	} else {
		errChan <- nil
	}
}

func makeEntry() *entry.Entry {
	sz := rand.Intn(ENTRY_MAX_SIZE)
	start := rand.Intn(ENTRY_PAD_SIZE - sz)
	dt := entryPad[start:(start + sz)]
	return &entry.Entry{
		TS:   entry.Now(),
		SRC:  entIp,
		Tag:  0,
		Data: dt,
	}
}

func makeEntryWithKey(key int64) *entry.Entry {
	sz := rand.Intn(ENTRY_MAX_SIZE)
	start := rand.Intn(ENTRY_PAD_SIZE - sz)
	dt := entryPad[start:(start + sz)]
	var ts entry.Timestamp
	ts.Sec = key
	return &entry.Entry{
		TS:   ts,
		SRC:  entIp,
		Tag:  0,
		Data: dt,
	}
}

func attachEVs(ent *entry.Entry, cnt int) (err error) {
	for i := range cnt {
		var val any
		id := uint8(i % 17)
		switch id {
		case 0:
			val = bool(true)
		case 1:
			val = byte(42)
		case 2:
			val = int8(32)
		case 3:
			val = int16(100)
		case 4:
			val = uint16(200)
		case 5:
			val = int32(300)
		case 6:
			val = uint32(400)
		case 7:
			val = int64(10000)
		case 8:
			val = uint64(10000)
		case 9:
			val = float32(9999)
		case 10:
			val = float64(3.14159)
		case 11:
			val = `stuff`
		case 12:
			val = []byte("things and that\r\n\t\x00")
		case 13:
			val = net.ParseIP("192.168.1.1")
		case 14:
			val, _ = net.ParseMAC("22:8c:9a:6b:39:04")
		case 15:
			val = time.Date(2022, 12, 25, 13, 21, 32, 12345, time.UTC)
		case 16:
			val = (time.Minute + 32*time.Second)
		default:
			val = []byte("so... damn... missed it uhuh")
		}
		if err = ent.AddEnumeratedValueEx(fmt.Sprintf("ev %d", i), val); err != nil {
			return
		}
	}
	return
}

// ---------------------------------------------------------------------
// Coverage for gravwell/issues#2820: EntryReaderWriterConfig.FlushTimeout /
// WriteBlockSize, EntryWriter.OverrideFlushTimeout, and the ordering fix on
// both Override* methods (validate before mutating, not after).
// ---------------------------------------------------------------------

func TestEntryReaderWriterConfigValidateDefaultsFlushSettings(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()

	cfg := EntryReaderWriterConfig{Conn: cli}
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	if cfg.FlushTimeout != defaultFlushTimeout {
		t.Fatalf("expected validate() to default FlushTimeout to %v, got %v", defaultFlushTimeout, cfg.FlushTimeout)
	}
	if cfg.WriteBlockSize != defaultWriteBlockSize {
		t.Fatalf("expected validate() to default WriteBlockSize to %d, got %d", defaultWriteBlockSize, cfg.WriteBlockSize)
	}

	// explicit positive values must survive validate() untouched
	cfg2 := EntryReaderWriterConfig{Conn: cli, FlushTimeout: 42 * time.Second, WriteBlockSize: 12345}
	if err := cfg2.validate(); err != nil {
		t.Fatalf("validate failed: %v", err)
	}
	if cfg2.FlushTimeout != 42*time.Second {
		t.Fatalf("validate() overwrote an explicit FlushTimeout: got %v", cfg2.FlushTimeout)
	}
	if cfg2.WriteBlockSize != 12345 {
		t.Fatalf("validate() overwrote an explicit WriteBlockSize: got %d", cfg2.WriteBlockSize)
	}
}

func TestOverrideFlushTimeoutRejectsInvalidWithoutMutating(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()

	ew, err := NewEntryWriterEx(EntryReaderWriterConfig{Conn: cli, FlushTimeout: 5 * time.Second, WriteBlockSize: minBufferSize})
	if err != nil {
		t.Fatalf("failed to build EntryWriter: %v", err)
	}

	for _, bad := range []time.Duration{0, -1, -time.Second} {
		if err := ew.OverrideFlushTimeout(bad); err == nil {
			t.Fatalf("expected OverrideFlushTimeout(%v) to be rejected", bad)
		}
		if ew.flushTimeout != 5*time.Second {
			t.Fatalf("OverrideFlushTimeout(%v) mutated flushTimeout to %v despite returning an error -- "+
				"validation must happen before the field is set, not after", bad, ew.flushTimeout)
		}
	}

	if err := ew.OverrideFlushTimeout(9 * time.Second); err != nil {
		t.Fatalf("expected a valid override to succeed: %v", err)
	}
	if ew.flushTimeout != 9*time.Second {
		t.Fatalf("expected flushTimeout to be updated to 9s, got %v", ew.flushTimeout)
	}
}

// TestOverrideFlushTimeoutActuallyChangesEnforcedTimeout is a regression test
// for a bug caught in review (gravwell/pull/2756): OverrideFlushTimeout only
// ever updated EntryWriter.flushTimeout, a field the actual write path never
// reads. fullSpeed.Write (and throttleConn.Write) re-derive their deadline
// from their own construction-time writeTimeout before every block, silently
// overwriting whatever flush() had just installed from ew.flushTimeout -- so
// a shrunk override never took effect. Confirmed in review: FlushTimeout: 5s
// + OverrideFlushTimeout(300ms) against a peer that never reads still failed
// at ~5s, not ~300ms. This proves the override changes real wall-clock
// enforcement, not just the struct field the test above stops at.
func TestOverrideFlushTimeoutActuallyChangesEnforcedTimeout(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close() // never read from -- nothing ever drains cli's writes

	ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
		Conn:           cli,
		BufferSize:     minBufferSize,
		FlushTimeout:   5 * time.Second,
		WriteBlockSize: minBufferSize,
	})
	if err != nil {
		t.Fatalf("failed to build EntryWriter: %v", err)
	}

	const shrunk = 300 * time.Millisecond
	if err := ew.OverrideFlushTimeout(shrunk); err != nil {
		t.Fatalf("OverrideFlushTimeout failed: %v", err)
	}

	// Bigger than BufferSize so encodeAndSendEntry is forced to flush()
	// explicitly before writing the data, against a pipe nothing ever reads.
	ent := &entry.Entry{TS: entry.Now(), Tag: 0, Data: make([]byte, minBufferSize*2)}

	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- ew.Write(ent) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected Write against a peer that never reads to fail once the shrunk override elapsed")
		}
		if !isTimeout(err) {
			t.Fatalf("expected a timeout error, got: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatalf("Write did not return within 7s -- OverrideFlushTimeout(%v) had no effect on the enforced "+
			"deadline (construction used FlushTimeout=5s)", shrunk)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Write took %v to fail, expected close to the overridden %v -- "+
			"OverrideFlushTimeout is not actually being honored by the write path", elapsed, shrunk)
	}
}

func TestOverrideAckTimeoutRejectsInvalidWithoutMutating(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()

	ew, err := NewEntryWriterEx(EntryReaderWriterConfig{Conn: cli, Timeout: 5 * time.Second, WriteBlockSize: minBufferSize})
	if err != nil {
		t.Fatalf("failed to build EntryWriter: %v", err)
	}

	for _, bad := range []time.Duration{0, -1, -time.Second} {
		if err := ew.OverrideAckTimeout(bad); err == nil {
			t.Fatalf("expected OverrideAckTimeout(%v) to be rejected", bad)
		}
		if ew.ackTimeout != 5*time.Second {
			t.Fatalf("OverrideAckTimeout(%v) mutated ackTimeout to %v despite returning an error -- "+
				"validation must happen before the field is set, not after", bad, ew.ackTimeout)
		}
	}

	if err := ew.OverrideAckTimeout(9 * time.Second); err != nil {
		t.Fatalf("expected a valid override to succeed: %v", err)
	}
	if ew.ackTimeout != 9*time.Second {
		t.Fatalf("expected ackTimeout to be updated to 9s, got %v", ew.ackTimeout)
	}
}

// TestEntryWriterWriteSurvivesSlowButAlivePeer proves the invariant from
// gravwell/issues#2820 holds all the way up at the EntryWriter level (not
// just the raw fullSpeed/throttleConn wrappers in throttle_test.go): a small
// FlushTimeout combined with a peer that drains slowly, but never stops,
// must not fail the write just because the total transfer outlasts a single
// FlushTimeout window. Reuses dialLoopback/slowReader from throttle_test.go.
func TestEntryWriterWriteSurvivesSlowButAlivePeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli, srv, cleanup := dialLoopback(t)
		defer cleanup()

		stop := make(chan struct{})
		defer close(stop)
		go slowReader(srv, slowPeerReadChunk, slowPeerReadDelay, stop)

		ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
			Conn:                  cli,
			OutstandingEntryCount: 16,
			BufferSize:            minBufferSize,
			FlushTimeout:          slowPeerWriteTimeout,
			WriteBlockSize:        slowPeerBlockSize,
		})
		if err != nil {
			t.Fatalf("failed to build EntryWriter: %v", err)
		}

		ent := &entry.Entry{TS: entry.Now(), Tag: 0, Data: make([]byte, slowPeerPayloadSize)}

		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- ew.Write(ent) }()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("expected Write to succeed against a slow but alive peer, got: %v", err)
			}
		case <-time.After(60 * time.Second):
			t.Fatal("EntryWriter.Write hung against a slow but alive peer")
		}
		elapsed := time.Since(start)
		if elapsed < slowPeerMinRealisticDuration {
			t.Fatalf("Write finished in %v, expected at least %v -- "+
				"test may not be exercising real backpressure", elapsed, slowPeerMinRealisticDuration)
		}
		t.Logf("EntryWriter.Write succeeded in %v against a peer slower than FlushTimeout (%v)", elapsed, slowPeerWriteTimeout)
	})
}

// ---------------------------------------------------------------------
// Regression coverage for a bug caught in review (gravwell/pull/2756):
// closeTimeout sets a bounding deadline on the connection up front so
// shutdown can't hang, but forceAckNoLock flushes at least once along the
// way (throwAckSync), and flush()/the conn's own Write() always clear the
// write deadline on their way out, success or not (see flush() and
// fullSpeed.Write/throttleConn.Write in throttle.go). That erases
// closeTimeout's own deadline before flshr.Close()/conn.Close() run. Those
// can still write to the wire in real usage (a compressor's trailer, a TLS
// close_notify), so without reinstating the deadline right before them,
// shutdown can stall forever against a peer that has stopped reading.
// ---------------------------------------------------------------------

// closeWritesCloser wraps a net.Conn so Close() itself performs one more
// write before closing the underlying connection, mimicking real protocols
// (ex: tls.Conn.Close() sending a close_notify record) where Close is not
// purely local and can block against an unresponsive peer.
type closeWritesCloser struct {
	net.Conn
}

func (c *closeWritesCloser) Close() error {
	_, werr := c.Conn.Write(make([]byte, stalledPeerPayloadSize))
	cerr := c.Conn.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func TestEntryWriterCloseDoesNotStallForever(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli, srv, cleanup := dialLoopback(t)
		defer cleanup()
		_ = srv // never read from -- a stalled peer, see dialLoopback's doc comment

		ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
			Conn:           &closeWritesCloser{Conn: cli},
			BufferSize:     minBufferSize,
			FlushTimeout:   300 * time.Millisecond,
			WriteBlockSize: minBufferSize,
		})
		if err != nil {
			t.Fatalf("failed to build EntryWriter: %v", err)
		}

		const closeBudget = 500 * time.Millisecond
		done := make(chan error, 1)
		go func() { done <- ew.closeTimeout(closeBudget) }()

		select {
		case <-done:
			// closeTimeout returned within its own budget (give or take the
			// watchdog's margin below) -- the reinstated deadline bounded the
			// stalled write inside conn.Close(), as expected.
		case <-time.After(closeBudget + 5*time.Second):
			t.Fatal("EntryWriter.closeTimeout stalled forever -- the deadline it set up front was cleared by an " +
				"intervening flush before conn.Close ran, leaving conn.Close's own write unbounded")
		}
	})
}

// ---------------------------------------------------------------------
// Regression coverage for bugs caught in review (gravwell/pull/2756), all
// variations on the same theme: something re-arms the per-block write deadline
// from flushTimeout and thereby escapes a bound somebody else set.
// ---------------------------------------------------------------------

// TestFlushSurvivesRateLimitSlowerThanFlushTimeout is the throttled twin of
// TestEntryWriterWriteSurvivesSlowButAlivePeer. throttleConn.Write used to
// derive ONE context for the whole call from the timeout flush() had just
// installed and hand it to every lm.WaitN, which quietly reimposed a "total
// transfer time" ceiling on the rate limited path -- the exact bound the
// per-block deadline exists to get rid of. Any flush needing more than
// flushTimeout worth of rate limited waiting failed against a peer that was
// draining perfectly happily.
func TestFlushSurvivesRateLimitSlowerThanFlushTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli, srv, cleanup := dialLoopback(t)
		defer cleanup()
		go io.Copy(io.Discard, srv) // always draining, never stalls

		const (
			bps          = 64 * 1024       // so burst is 64KB
			blockSize    = 16 * 1024       // one block waits ~250ms, well inside flushTimeout
			payload      = 256 * 1024      // ~3s of rate limited waiting in total
			flushTimeout = 2 * time.Second // shorter than that total, longer than any single block
			minExpected  = 2500 * time.Millisecond
		)

		ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
			Conn:                  cli,
			OutstandingEntryCount: MAX_UNCONFIRMED_COUNT,
			BufferSize:            WRITE_BUFFER_SIZE,
			Timeout:               CLOSING_SERVICE_ACK_TIMEOUT,
			FlushTimeout:          flushTimeout,
			WriteBlockSize:        blockSize,
		})
		if err != nil {
			t.Fatalf("failed to build EntryWriter: %v", err)
		}
		//exactly what muxer.go does once a THROTTLE command arrives mid-stream
		ew.setConn(newParent(bps, 0).newThrottleConn(ew.conn, ew.flushTimeout, ew.writeBlockSize))

		ew.mtx.Lock()
		defer ew.mtx.Unlock()
		if err = ew.writeAll(make([]byte, payload)); err != nil {
			t.Fatalf("failed to buffer test payload: %v", err)
		}

		start := time.Now()
		err = ew.flush()
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("flush of %d bytes at %d bytes/sec failed after %v against an always draining peer: %v -- "+
				"the rate limiter wait is bounded per call instead of per block, so it still enforces a total "+
				"transfer time limit", payload, bps, elapsed, err)
		}
		if elapsed < minExpected {
			t.Fatalf("flush finished in %v, expected at least %v -- the rate limit was not actually applied, "+
				"so this proves nothing", elapsed, minExpected)
		}
	})
}

// stalledWriter builds an EntryWriter over a peer that never reads, with
// stalledPeerPayloadSize bytes parked in the bufio buffer so the next flush has
// something to block on.  The peer is one end of a net.Pipe (see dialLoopback
// in throttle_test.go), so the first block already blocks.
func stalledWriter(t *testing.T, flushTimeout time.Duration) *EntryWriter {
	t.Helper()
	cli, srv, cleanup := dialLoopback(t)
	t.Cleanup(cleanup)
	_ = srv // never read from -- a stalled peer

	ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
		Conn:                  cli,
		OutstandingEntryCount: MAX_UNCONFIRMED_COUNT,
		BufferSize:            2 * stalledPeerPayloadSize, // room to park it without auto-flushing first
		Timeout:               CLOSING_SERVICE_ACK_TIMEOUT,
		FlushTimeout:          flushTimeout,
		WriteBlockSize:        defaultWriteBlockSize,
	})
	if err != nil {
		t.Fatalf("failed to build EntryWriter: %v", err)
	}
	ew.mtx.Lock()
	defer ew.mtx.Unlock()
	if err = ew.writeAll(make([]byte, stalledPeerPayloadSize)); err != nil {
		t.Fatalf("failed to buffer test payload: %v", err)
	}
	return ew
}

// TestCloseTimeoutHonorsBudgetAgainstStalledPeer pins the invariant that
// closeTimeout(to) actually returns within roughly to. Setting a deadline on
// the connection up front is not enough: forceAckNoLock flushes on the way
// through, flush() re-arms the write deadline from flushTimeout, and the conn's
// own Write loop re-arms it again before every block -- so a stalled peer used
// to hold shutdown open for a full flushTimeout (30s with the production
// default) no matter how short a budget the caller asked for.
func TestCloseTimeoutHonorsBudgetAgainstStalledPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			flushTimeout = 10 * time.Second
			closeBudget  = time.Second
		)
		ew := stalledWriter(t, flushTimeout)

		start := time.Now()
		done := make(chan struct{})
		go func() {
			ew.closeTimeout(closeBudget)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(flushTimeout):
			t.Fatalf("closeTimeout(%v) ran for at least %v -- flush() re-armed the write deadline from "+
				"flushTimeout (%v) and escaped the close budget", closeBudget, flushTimeout, flushTimeout)
		}
		if elapsed := time.Since(start); elapsed > closeBudget+2*time.Second {
			t.Fatalf("closeTimeout(%v) took %v", closeBudget, elapsed)
		}
	})
}

// TestForceAckCtxHonorsBudgetAgainstStalledPeer is the same invariant one layer
// up the shutdown path: IngestMuxer.syncAndCloseConnection calls
// syncTimeout(connectionShutdownSyncTimeout) before Close, which lands in
// forceAckCtx. forceAckNoLock only consults ctx between ack service rounds, so
// without clamping flush() too, the sync leg burns a whole flushTimeout against
// a stalled indexer before the close leg even starts.
func TestForceAckCtxHonorsBudgetAgainstStalledPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			flushTimeout = 10 * time.Second
			syncBudget   = time.Second
		)
		ew := stalledWriter(t, flushTimeout)

		ctx, cf := context.WithTimeout(context.Background(), syncBudget)
		defer cf()

		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- ew.forceAckCtx(ctx) }()

		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected forceAckCtx against a stalled peer to fail")
			}
		case <-time.After(flushTimeout):
			t.Fatalf("forceAckCtx blew past its %v context budget and ran for at least %v -- flush() re-armed "+
				"the write deadline from flushTimeout (%v)", syncBudget, flushTimeout, flushTimeout)
		}
		if elapsed := time.Since(start); elapsed > syncBudget+2*time.Second {
			t.Fatalf("forceAckCtx with a %v budget took %v", syncBudget, elapsed)
		}
	})
}

// TestOverrideFlushTimeoutReachesNestedConn covers the throttled half of
// TestOverrideFlushTimeoutActuallyChangesEnforcedTimeout. muxer.go installs a
// rate-limited connection by wrapping the EntryWriter's EXISTING conn (already
// a fullSpeed) in a throttleConn, so the two nest. Both arm a deadline before
// every block and the inner one arms last, which means updating only the
// outermost wrapper leaves the inner, stale value in force. Asserted on the
// fields rather than on wall-clock, because the enforced value is what is
// actually under test and real socket timing only adds flake.
func TestOverrideFlushTimeoutReachesNestedConn(t *testing.T) {
	cli, srv, cleanup := dialLoopback(t)
	defer cleanup()
	_ = srv

	ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
		Conn:           cli,
		BufferSize:     minBufferSize,
		FlushTimeout:   5 * time.Second,
		WriteBlockSize: minBufferSize,
	})
	if err != nil {
		t.Fatalf("failed to build EntryWriter: %v", err)
	}
	inner, ok := ew.conn.(*fullSpeed)
	if !ok {
		t.Fatalf("expected the base conn to be a *fullSpeed, got %T", ew.conn)
	}

	// exactly what muxer.go does once a THROTTLE command arrives mid-stream
	ew.setConn(newParent(1<<30, 0).newThrottleConn(ew.conn, ew.flushTimeout, ew.writeBlockSize))

	const shrunk = 300 * time.Millisecond
	if err = ew.OverrideFlushTimeout(shrunk); err != nil {
		t.Fatalf("OverrideFlushTimeout failed: %v", err)
	}

	outer, ok := ew.conn.(*throttleConn)
	if !ok {
		t.Fatalf("expected the wrapped conn to be a *throttleConn, got %T", ew.conn)
	}
	if outer.writeTimeout != shrunk {
		t.Fatalf("outer throttleConn still enforcing %v, want %v", outer.writeTimeout, shrunk)
	}
	if inner.writeTimeout != shrunk {
		t.Fatalf("inner fullSpeed still enforcing %v, want %v -- the override stopped at the outer wrapper, "+
			"and the inner one arms its deadline last so its stale value is the one actually in force",
			inner.writeTimeout, shrunk)
	}
}

// TestClampFlushTimeoutNeverLoosensAnAlreadyTightBudget pins down
// clampFlushTimeout's own guard directly, rather than only through
// closeTimeout/forceAckCtx's integration tests above (which only ever
// exercise the tightening case: a long flushTimeout clamped down to a short
// caller budget). Nothing else proves the opposite -- if FlushTimeout was
// already configured tighter than the budget a caller hands in, clamping must
// be a no-op, not loosen it back up. Silently loosening would reintroduce the
// exact bug clampFlushTimeout exists to fix, just triggered by an unusual
// config (a deliberately tight FlushTimeout) instead of a stalled peer.
func TestClampFlushTimeoutNeverLoosensAnAlreadyTightBudget(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()

	const configured = 300 * time.Millisecond
	ew, err := NewEntryWriterEx(EntryReaderWriterConfig{
		Conn:           cli,
		BufferSize:     minBufferSize,
		FlushTimeout:   configured,
		WriteBlockSize: minBufferSize,
	})
	if err != nil {
		t.Fatalf("failed to build EntryWriter: %v", err)
	}
	fs, ok := ew.conn.(*fullSpeed)
	if !ok {
		t.Fatalf("expected the base conn to be a *fullSpeed, got %T", ew.conn)
	}

	noopCases := []struct {
		name string
		dur  time.Duration
	}{
		{"zero budget is a no-op", 0},
		{"negative budget is a no-op", -time.Second},
		{"budget looser than the configured timeout does not loosen it", configured + time.Second},
		{"budget exactly equal to the configured timeout is left alone", configured},
	}
	for _, tt := range noopCases {
		t.Run(tt.name, func(t *testing.T) {
			ew.mtx.Lock()
			defer ew.mtx.Unlock()

			restore := ew.clampFlushTimeout(tt.dur)
			if ew.flushTimeout != configured {
				t.Fatalf("flushTimeout changed to %v, want unchanged %v", ew.flushTimeout, configured)
			}
			if fs.writeTimeout != configured {
				t.Fatalf("conn's writeTimeout changed to %v, want unchanged %v", fs.writeTimeout, configured)
			}
			restore()
			if ew.flushTimeout != configured || fs.writeTimeout != configured {
				t.Fatalf("restore corrupted state: flushTimeout=%v writeTimeout=%v, want both %v",
					ew.flushTimeout, fs.writeTimeout, configured)
			}
		})
	}

	// For contrast: a genuinely tighter budget must still apply, and restore
	// afterward, so the no-op cases above are proven against a clamp that
	// actually works rather than one that has quietly stopped doing anything.
	t.Run("a genuinely tighter budget clamps and then restores", func(t *testing.T) {
		ew.mtx.Lock()
		defer ew.mtx.Unlock()

		const tighter = 50 * time.Millisecond
		restore := ew.clampFlushTimeout(tighter)
		if ew.flushTimeout != tighter {
			t.Fatalf("flushTimeout = %v, want clamped to %v", ew.flushTimeout, tighter)
		}
		if fs.writeTimeout != tighter {
			t.Fatalf("conn's writeTimeout = %v, want clamped to %v", fs.writeTimeout, tighter)
		}
		restore()
		if ew.flushTimeout != configured {
			t.Fatalf("flushTimeout after restore = %v, want restored to %v", ew.flushTimeout, configured)
		}
		if fs.writeTimeout != configured {
			t.Fatalf("conn's writeTimeout after restore = %v, want restored to %v", fs.writeTimeout, configured)
		}
	})
}
