//go:build noci

package files_test

import (
	"encoding/csv"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Pallinder/go-randomdata"
	"github.com/gravwell/gravwell/v4/gwcli/internal/testsupport"
	"github.com/gravwell/gravwell/v4/gwcli/internal/tree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	username, password string = "admin", "changeme"
)

var (
	meta   []string
	server string
)

func init() {
	server = testsupport.Server()
	meta = []string{"--insecure", "-x", "-u", username, "--server=" + server}
}

func TestCreateEditDownload(t *testing.T) {
	tDir := t.TempDir()
	t.Setenv("GRAVWELL_PASSWORD", password)

	// create a file to upload
	var (
		fileSize int64
		filePath string
	)
	{
		filePath = path.Join(tDir, t.Name()+"create.txt")
		f, err := os.Create(filePath)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(randomdata.RandStringRunes(50))
		f.Sync()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal()
		}
		fileSize = fi.Size()
		f.Close()
	}

	var (
		fileName = randomdata.SillyName() + strconv.FormatInt(fileSize, 10)
		fileDesc = "from " + t.Name()
	)

	{ // create the new file
		var sbErr strings.Builder
		if ec := tree.Execute(append(meta, []string{"files", "create",
			"-n", fileName,
			"-d", fileDesc,
			"-f", filePath,
		}...), tree.ExecuteOptions{Stderr: &sbErr}); ec != 0 {
			t.Fatal("bad error code. STDERR: ", sbErr.String())
		}
	}
	// check for the new file
	fileID, desc, fileLbls := listForItem(t, fileName, fileSize)
	// validate
	if desc != fileDesc {
		t.Error("retrieved incorrect description", testsupport.ExpectedActual(fileDesc, desc))
	}
	if !testsupport.SlicesUnorderedEqual(fileLbls, []string{""}) { // we did not provide any labels, so split should return a single, empty element
		t.Error("assigned labels do not match given labels", testsupport.ExpectedActual([]string{}, fileLbls))
	}
	t.Logf("found new file with %v", fileID)

	// check that we can alter one of the properties
	fileLbls = []string{"lbl1", "lbl2", "thirdthing"}
	{
		var sbErr strings.Builder
		if ec := tree.Execute(append(meta, []string{"files", "edit", "-i", fileID,
			"--labels=" + strings.Join(fileLbls, ","), // just add some labels
		}...), tree.ExecuteOptions{Stderr: &sbErr}); ec != 0 {
			t.Fatal("bad error code. STDERR: ", sbErr.String())
		}
		id, setDesc, setLbls := listForItem(t, fileName, fileSize)
		if id != fileID {
			t.Error("incorrect file ID", testsupport.ExpectedActual(fileID, id))
		}
		if desc != setDesc {
			t.Error("incorrect description", testsupport.ExpectedActual(desc, setDesc))
		}
		if !testsupport.SlicesUnorderedEqual(fileLbls, setLbls) {
			t.Error("incorrect labels set by edit", testsupport.ExpectedActual(fileLbls, setLbls))
		}
	}

	// check for the altered file
	fileID, desc, fileLbls = listForItem(t, fileName, fileSize)
	// validate
	if desc != fileDesc { // should not have changed
		t.Error("retrieved incorrect description", testsupport.ExpectedActual(fileDesc, desc))
	}
	if !testsupport.SlicesUnorderedEqual(fileLbls, []string{"lbl1", "lbl2", "thirdthing"}) { // we did not provide any labels, so split should return a single, empty element
		t.Error("assigned labels do not match given labels", testsupport.ExpectedActual([]string{}, fileLbls))
	}
	t.Logf("found edited file with %v", fileID)

	time.Sleep(1 * time.Second)

	// redownload the file
	{
		actualContent := downloadFile(t, fileID)
		expectedContent, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatal("failed to read original file: ", err)
		}
		assert.Equal(t, string(expectedContent), actualContent)
	}
	// replace the content of the file
	var (
		newFilePath string
		newFileSize int64
	)
	{ // create new content
		newFilePath = path.Join(tDir, t.Name()+"create_replace.txt")
		f, err := os.Create(newFilePath)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(randomdata.RandStringRunes(50))
		f.Sync()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal()
		}
		newFileSize = fi.Size()
		f.Close()
	}
	var sbOut, sbErr strings.Builder
	require.Zero(t,
		tree.Execute(append(testsupport.MetaArgs(t, false, testsupport.WithDefaults()), "files", "replace", "--path", newFilePath, fileID),
			tree.ExecuteOptions{
				Stdout: &sbOut,
				Stderr: &sbErr,
			}),
		sbErr.String(),
	)
	{ // validate metadata and new contents
		gotID, gotDescription, gotLbls := listForItem(t, fileName, newFileSize)
		assert.Equal(t, fileID, gotID)
		assert.Equal(t, fileDesc, gotDescription)
		assert.Equal(t, fileLbls, gotLbls)
		actualContent := downloadFile(t, fileID)
		expectedContent, err := os.ReadFile(newFilePath)
		assert.Nil(t, err)
		assert.Equal(t, string(expectedContent), string(actualContent))
	}

}

// listForItem executes "list", identifies a row with the given name, and returns its details.
func listForItem(t *testing.T, name string, size int64) (id string, description string, labels []string) {
	// create a file to write results to
	resultPath := path.Join(t.TempDir(), t.Name()+"list.txt")
	var sbErr strings.Builder
	if ec := tree.Execute(append(meta, []string{"files", "list",
		"--csv",
		"-o", resultPath,
		"--columns", "ID,Name,Description,Size,Labels",
	}...), tree.ExecuteOptions{Stderr: &sbErr}); ec != 0 {
		t.Fatal("bad error code. STDERR: ", sbErr.String())
	}
	// slurp the file we wrote to
	var rows [][]string
	{
		f, err := os.Open(resultPath)
		if err != nil {
			t.Error(err)
		}
		rdr := csv.NewReader(f)
		rows, err = rdr.ReadAll()
		if err != nil {
			t.Fatal(err)
		} else if len(rows) < 1 {
			t.Fatal("no rows returned")
		}
	}
	t.Log("columns:\n", rows[0], "\n")
	if len(rows[0]) != 5 {
		t.Fatal("incorrect column count", testsupport.ExpectedActual(5, len(rows[0])))
	}
	for i := 1; i < len(rows); i++ {
		row := rows[i]

		// check if this is our row
		if row[1] != name {
			continue
		}
		// validate size
		reportedSize, err := strconv.ParseInt(row[3], 10, 64)
		if err != nil {
			t.Errorf("failed to parse %s into an int: %v", row[3], err)
		}
		if reportedSize != size {
			t.Fatal("incorrect size", testsupport.ExpectedActual(size, reportedSize))
		}
		// fetch data to return
		description = row[2]
		labels = strings.Split(strings.Trim(row[4], "[]"), " ") // slice off the brackets and split the labels into an array
		return row[0], description, labels
	}
	t.Fatalf("found no rows with name %v. Rows: %v", name, rows[1:])
	return
}

func downloadFile(t *testing.T, fileID string) (content string) {
	resultPath := path.Join(t.ArtifactDir(), "download"+randomdata.Digits(8)+".txt")
	args := append(meta, []string{"files", "download", "-o", resultPath, fileID}...)
	t.Logf("downloading file (ID: %v) to %s", fileID, resultPath)
	// execute spins up singletons for us
	var sbErr strings.Builder
	if ec := tree.Execute(args, tree.ExecuteOptions{Stderr: &sbErr}); ec != 0 {
		t.Fatal("bad error code. STDERR: ", sbErr.String())
	}
	// check the file
	dl, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal("failed to read download: ", err)
	}
	return string(dl)
}
