package rotatefile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/dump"
	"github.com/gookit/goutil/fsutil"
	"github.com/gookit/goutil/mathutil"
	"github.com/gookit/goutil/x/assert"
	"github.com/gookit/rotatefile"
	"github.com/gookit/rotatefile/internal"
)

func TestNewWriter(t *testing.T) {
	testFile := "testdata/test_writer.log"
	assert.NoErr(t, fsutil.DeleteIfExist(testFile))

	w, err := rotatefile.NewConfig(testFile).Create()
	assert.NoErr(t, err)

	c := w.Config()
	// dump.P(c)
	assert.Eq(t, c.MaxSize, rotatefile.DefaultMaxSize)

	_, err = w.WriteString("info log message\n")
	assert.NoErr(t, err)
	assert.True(t, fsutil.IsFile(testFile))

	assert.NoErr(t, w.Sync())
	assert.NoErr(t, w.Flush())
	assert.NoErr(t, w.Close())

	w, err = rotatefile.NewWriterWith(rotatefile.WithFilepath(testFile))
	assert.NoErr(t, err)
	assert.Eq(t, w.Config().Filepath, testFile)
}

func TestWriter_Rotate_modeCreate(t *testing.T) {
	logfile := "testdata/mode_create.log"

	c := rotatefile.NewConfig(logfile)
	c.RotateMode = rotatefile.ModeCreate
	// set before Create: mutating BackupNum after Create races with the async
	// cleaner goroutine (config is expected to be immutable while writing).
	c.BackupNum = 2

	wr, err := c.Create()
	assert.NoErr(t, err)
	_, err = wr.WriteString("[INFO] this is a log message\n")
	assert.NoErr(t, err)
	assert.False(t, fsutil.IsFile(logfile))

	ls, err := filepath.Glob("testdata/mode_create*")
	assert.NoErr(t, err)
	assert.Len(t, ls, 1)

	for i := 0; i < 20; i++ {
		_, err = wr.WriteString("[INFO] this is a log message, idx=" + mathutil.String(i) + "\n")
		assert.NoErr(t, err)
	}

	// test clean and backup
	c.MaxSize = 128
	err = wr.Rotate()
	assert.NoErr(t, err)
	_, err = wr.WriteString("hi, rotated\n")
	assert.NoErr(t, err)
}

func TestWriter_rotateByTime(t *testing.T) {
	logfile := "testdata/rotate-by-time.log"
	c := rotatefile.NewConfig(logfile).With(func(c *rotatefile.Config) {
		c.DebugMode = true
		c.Compress = true
		c.CleanOnClose = true
		c.RotateTime = rotatefile.EverySecond * 2
	})

	w, err := c.Create()
	assert.NoErr(t, err)
	defer func() {
		_ = w.Close()
	}()

	for i := 0; i < 5; i++ {
		_, err = w.WriteString("[INFO] this is a log message, idx=" + mathutil.String(i) + "\n")
		assert.NoErr(t, err)
		time.Sleep(time.Second)
	}

	files := fsutil.Glob(internal.BuildGlobPattern(logfile))
	dump.P(files)

}

func TestWriter_Clean(t *testing.T) {
	logfile := "testdata/writer_clean.log"

	c := rotatefile.NewConfig(logfile)
	c.MaxSize = 128 // will rotate by size

	wr, err := c.Create()
	assert.NoErr(t, err)

	for i := 0; i < 20; i++ {
		_, err = wr.WriteString("[INFO] this is a log message, idx=" + mathutil.String(i) + "\n")
		assert.NoErr(t, err)
	}

	assert.True(t, fsutil.IsFile(logfile))
	_, err = wr.WriteString("hi\n")
	assert.NoErr(t, err)

	files := fsutil.Glob(internal.BuildGlobPattern(logfile))
	dump.P(files)

	// stop the async cleaner (joins the background goroutine) before mutating the
	// shared config below. Config is expected to be immutable while writing.
	assert.NoErr(t, wr.Close())

	// test clean error
	t.Run("clean error", func(t *testing.T) {
		c.BackupNum = 0
		c.BackupTime = 0
		assert.Err(t, wr.Clean())
	})

	// test clean and compress backup
	t.Run("clean and compress", func(t *testing.T) {
		c.BackupNum = 2
		c.Compress = true
		err = wr.Clean()
		assert.NoErr(t, err)

		files := fsutil.Glob(internal.BuildGlobPattern(logfile))
		assert.Lt(t, 2, len(files))
	})
}

// test writer compress
func TestWriter_Compress(t *testing.T) {
	logfile := "testdata/test_compress.log"

	c := rotatefile.NewConfig(logfile)
	c.MaxSize = 128 // will rotate by size
	c.With(rotatefile.WithDebugMode)

	wr, err := c.Create()
	assert.NoErr(t, err)

	for i := 0; i < 20; i++ {
		_, err = wr.WriteString("[INFO] this is a log message, idx=" + mathutil.String(i) + "\n")
		assert.NoErr(t, err)
	}

	assert.True(t, fsutil.IsFile(logfile))
	_, err = wr.WriteString("hi\n")
	assert.NoErr(t, err)
	wr.MustClose()

	files := fsutil.Glob(internal.BuildGlobPattern(logfile))
	assert.NotEmpty(t, files)
	dump.P(files)

	// test clean and compress backup
	t.Run("compress backup", func(t *testing.T) {
		c := rotatefile.NewConfig(logfile,
			rotatefile.WithDebugMode, rotatefile.WithCompress,
			rotatefile.WithBackupNum(2),
		)

		wr, err := c.Create()
		assert.NoErr(t, err)
		defer wr.MustClose()

		err = wr.Clean()
		assert.NoErr(t, err)

		files := fsutil.Glob(internal.BuildGlobPattern(logfile))
		assert.Lt(t, 2, len(files))
		dump.P(files)
	})
}

func TestWriter_Clean_otherFiles(t *testing.T) {
	own := []string{
		"app.20260101.log", "app.20260101_1500.log", "app.26010115_894136.log",
		"app.20260101_1500_894136.log", "app.20260101.log.gz", "app.log.20260101",
	}
	others := []string{"app-access.log", "app.access.log", "app.access.20260101.log", "app2.log", "application.log", "app_config.yaml"}

	newWriter := func(t *testing.T, fn rotatefile.ConfigFn) (string, *rotatefile.Writer) {
		dir := t.TempDir()
		old := time.Now().Add(-48 * time.Hour)
		for i, name := range append(append([]string{}, own...), others...) {
			path := filepath.Join(dir, name)
			assert.NoErr(t, os.WriteFile(path, []byte(name), 0644))
			mtime := old.Add(time.Duration(i) * time.Minute)
			assert.NoErr(t, os.Chtimes(path, mtime, mtime))
		}

		w, err := rotatefile.NewWriterWith(rotatefile.WithFilepath(filepath.Join(dir, "app.log")), fn)
		assert.NoErr(t, err)
		return dir, w
	}
	check := func(t *testing.T, dir string, ownNum int) {
		num := 0
		for _, name := range own {
			if fsutil.IsFile(filepath.Join(dir, name)) {
				num++
			}
		}
		assert.Eq(t, ownNum, num)
		for _, name := range others {
			assert.True(t, fsutil.IsFile(filepath.Join(dir, name)), name)
		}
	}

	t.Run("by num", func(t *testing.T) {
		dir, w := newWriter(t, func(c *rotatefile.Config) { c.BackupNum, c.BackupTime = 1, 0 })
		assert.NoErr(t, w.Clean())
		assert.NoErr(t, w.Close())
		check(t, dir, 1)
	})

	t.Run("by time", func(t *testing.T) {
		dir, w := newWriter(t, func(c *rotatefile.Config) { c.BackupNum, c.BackupTime = 0, 24 })
		assert.NoErr(t, w.Clean())
		assert.NoErr(t, w.Close())
		check(t, dir, 0)
	})
}

// Periods without any write should not rotate the file again on the next writes.
func TestWriter_Rotate_byTimeAfterIdle(t *testing.T) {
	for _, mode := range []rotatefile.RotateMode{rotatefile.ModeRename, rotatefile.ModeCreate} {
		t.Run(mode.String(), func(t *testing.T) {
			dir := t.TempDir()
			mt := rotatefile.NewMockClock("2026-03-01 08:10:00")
			w, err := rotatefile.NewWriterWith(func(c *rotatefile.Config) {
				c.TimeClock = mt
				c.Filepath = filepath.Join(dir, "idle.log")
				c.RotateTime = rotatefile.EveryHour
				c.RotateMode = mode
			})
			assert.NoErr(t, err)

			write := func(s string) {
				_, err := w.WriteString(s)
				assert.NoErr(t, err)
			}
			write("a")
			mt.Add(6 * time.Hour) // 14:10
			for i := 0; i < 5; i++ {
				write("b")
			}
			mt.Add(time.Hour) // 15:10
			write("c")
			write("d")
			assert.NoErr(t, w.Close())

			// the line that passes the rotate time is still written to the old file
			want := map[string]string{
				"idle.20260301_0800.log": "ab",
				"idle.20260301_1400.log": "bbbbc",
			}
			if mode == rotatefile.ModeCreate {
				want["idle.20260301_1500.log"] = "d"
			} else {
				want["idle.log"] = "d"
			}
			got := map[string]string{}
			for _, file := range fsutil.Glob(filepath.Join(dir, "*")) {
				got[filepath.Base(file)] = fsutil.ReadString(file)
			}
			assert.Eq(t, want, got)
		})
	}
}

// A day has 23 or 25 hours when the clocks change, the file should still be
// rotated at the end of the day.
func TestWriter_Rotate_everyDayClockChange(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	assert.NoErr(t, err)

	tests := map[string]time.Time{
		"spring": time.Date(2026, 3, 7, 23, 0, 0, 0, loc),   // clocks change on 03-08
		"autumn": time.Date(2026, 10, 31, 23, 0, 0, 0, loc), // clocks change on 11-01
	}
	for name, start := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			// the background cleaner reads the clock too, so use the concurrency-safe one
			mt := rotatefile.NewMockClock("2000-01-01 00:00:00")
			mt.Add(start.Sub(mt.Now()))
			now := func() time.Time { return mt.Now().In(loc) }
			w, err := rotatefile.NewWriterWith(func(c *rotatefile.Config) {
				c.TimeClock = rotatefile.ClockFn(now)
				c.Filepath = filepath.Join(dir, "day.log")
				c.RotateTime = rotatefile.EveryDay
			})
			assert.NoErr(t, err)

			// write every 30 minutes, for three days.
			for end := start.AddDate(0, 0, 3); now().Before(end); mt.Add(30 * time.Minute) {
				_, err = w.WriteString(now().Format("0102 15:04\n"))
				assert.NoErr(t, err)
			}
			assert.NoErr(t, w.Close())

			for i := 1; i < 3; i++ {
				day := start.AddDate(0, 0, i)
				text := fsutil.ReadString(filepath.Join(dir, day.Format("day.20060102.log")))
				// the line that passes the rotate time is still written to the old file
				assert.StrContains(t, text, day.Format("0102")+" 00:30\n")
				assert.True(t, strings.HasSuffix(text, day.Format("0102")+" 23:30\n"+day.AddDate(0, 0, 1).Format("0102")+" 00:00\n"))
			}
		})
	}
}
