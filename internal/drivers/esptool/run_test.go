package esptool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// envFake makes this test binary act as esptool or espefuse: it prints
// its arguments and folder, and does what fakeTool says.
const envFake = "BENCHHUB_ESPTOOL_RUN_TEST"

func TestMain(m *testing.M) {
	if os.Getenv(envFake) != "" {
		os.Exit(fakeTool(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeTool stands in for esptool and espefuse in TestRun. "read_flash A
// N FILE" writes FILE; "touch FILE" changes an input; "fail" exits 2.
func fakeTool(args []string) int {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), filepath.Ext(os.Args[0]))
	wd, _ := os.Getwd()
	fmt.Printf("%s v4.8.1\n", name)
	fmt.Printf("args: %s\n", strings.Join(args, " "))
	fmt.Printf("dir: %s\n", wd)
	if b, err := io.ReadAll(os.Stdin); err != nil || len(b) != 0 {
		fmt.Println("stdin is not empty")
		return 3
	}
	for i, a := range args {
		switch a {
		case "read_flash":
			_ = os.WriteFile(args[i+3], []byte("FLASH"), 0o644)
		case "touch":
			_ = os.WriteFile(args[i+1], []byte("CHANGED"), 0o644)
		case "show":
			b, _ := os.ReadFile(args[i+1])
			fmt.Printf("%s holds %s\n", args[i+1], b)
		case "fail":
			fmt.Println("A fatal error occurred: Failed to connect")
			return 2
		}
	}
	return 0
}

// The arguments an agent gives reach esptool unchanged, except those that
// would reach past the console's port or the run's own folder.
func TestCheckArgs(t *testing.T) {
	good := [][]string{
		{"--no-stub", "get_security_info"},
		{"summary", "--format", "json", "DIS_DOWNLOAD_MANUAL_ENCRYPT", "SECURE_BOOT_EN", "KEY_PURPOSE_0"},
		{"--do-not-confirm", "burn_efuse", "SPI_BOOT_CRYPT_CNT", "0x1"},
		strings.Fields("-b 460800 --no-stub --after no_reset write_flash --force --flash_mode keep --flash_freq keep --flash_size keep 0x23000 nvs.bin --encrypt-files 0x1b000 otadata.bin 0x30000 app.bin"),
		strings.Fields("--chip esp32s3 --before=default_reset write-flash --encrypt 0x30000 app.bin"),
		{"burn_custom_mac", "AA:BB:CC:DD:EE:FF"},
		{"read_flash", "0x11000", "0x5000", "keep.bin"},
		{"-c", "esp32s3", "merge_bin", "-o", "merged.bin", "0x0", "boot.bin"},
		{"--port-filter", "vid=0x303a", "chip_id"},
		{"-b921600", "-fm", "dio", "--file_name=dump.bin", "COM", "COM12x"},
		{"burn_key", "BLOCK_KEY0", "key.bin", "XTS_AES_128_KEY"},
	}
	for _, args := range good {
		if err := CheckArgs(args); err != nil {
			t.Errorf("%q refused: %v", args, err)
		}
	}
	bad := map[string][]string{
		"port":              {"--port", "COM3", "chip_id"},
		"short port":        {"-p", "COM3"},
		"port=":             {"--port=COM3"},
		"attached port":     {"-pCOM3"},
		"abbreviated port":  {"--po", "COM3"},
		"abbreviated port=": {"--por=COM3"},
		"shortest port":     {"--p", "COM3"},
		"port in a cluster": {"-tp", "COM3"},
		"argument file":     {"@flash_args"},
		"absolute path":     {"write_flash", "0x0", "/etc/passwd"},
		"parent":            {"write_flash", "0x0", `..\secret.bin`},
		"subfolder":         {"write_flash", "0x0", "bootloader/bootloader.bin"},
		"drive relative":    {"write_flash", "0x0", "C:secret.bin"},
		"drive in a value":  {"--file_name=C:dump.bin"},
		"drive attached":    {"-oD:merged.bin"},
		"device":            {"read_flash", "0", "0x100", "COM12"},
		"device with ext":   {"read_flash", "0", "0x100", "nul.bin"},
		"console device":    {"write_flash", "0x0", "CONIN$"},
		"device in a value": {"--file_name=aux.txt"},
		"device attached":   {"-oLPT1"},
		"execute_scripts":   {"execute_scripts", "burn.py"},
		"execute-scripts":   {"execute-scripts", "burn"},
		"python module":     {"read_flash", "0", "0x100", "serial.py"},
		"library":           {"read_flash", "0", "0x100", "version.DLL"},
		"python path file":  {"--file_name=evil.pth"},
		"nul byte":          {"chip_id\x00"},
		"too long":          {strings.Repeat("a", 5000)},
	}
	for name, args := range bad {
		if err := CheckArgs(args); err == nil {
			t.Errorf("%s: %q accepted", name, args)
		}
	}
	if err := CheckArgs(make([]string, MaxArgs+1)); err == nil {
		t.Error("too many arguments accepted")
	}
}

func TestCheckName(t *testing.T) {
	for _, ok := range []string{"app.bin", "keep.bin", "bootloader.bin", "key_0.pem", "a"} {
		if err := CheckName(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b.bin", `a\b.bin`, "C:x.bin", "COM3", "nul.txt", "esptool.py",
		"x.dll", "-p", "@args", "app.bin.", "app.bin ", strings.Repeat("a", 300)} {
		if err := CheckName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// benchhub gives the port; the device's chip and speed are defaults that
// the agent's own arguments override.
func TestRunArgs(t *testing.T) {
	c := Config{Port: "COM7", Chip: "esp32s3"}
	for _, tc := range []struct {
		program string
		cfg     Config
		args    string
		want    string
	}{
		{ProgramEsptool, c, "chip_id", "--port COM7 --chip esp32s3 --baud 460800 chip_id"},
		{ProgramEsptool, Config{Port: "COM7", Baud: 921600}, "chip_id", "--port COM7 --baud 921600 chip_id"},
		{ProgramEsptool, c, "-c esp32 -b 115200 chip_id", "--port COM7 -c esp32 -b 115200 chip_id"},
		{ProgramEsptool, c, "--chip=esp32 --baud=115200 chip_id", "--port COM7 --chip=esp32 --baud=115200 chip_id"},
		{ProgramEsptool, c, "--ch esp32 -b115200 chip_id", "--port COM7 --ch esp32 -b115200 chip_id"},
		{ProgramEspefuse, c, "summary", "--port COM7 --chip esp32s3 summary"},
		{ProgramEspefuse, Config{Port: "COM7"}, "summary", "--port COM7 summary"},
	} {
		got := strings.Join(tc.cfg.runArgs(tc.program, strings.Fields(tc.args)), " ")
		if got != tc.want {
			t.Errorf("%s %s:\n got %s\nwant %s", tc.program, tc.args, got, tc.want)
		}
	}
}

func TestFindEspefuse(t *testing.T) {
	old := lookPath
	t.Cleanup(func() { lookPath = old })
	lookPath = func(name string) (string, error) {
		if name == "espefuse.py" || name == "python3" {
			return "/opt/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	if got, err := FindEspefuse(""); err != nil || strings.Join(got, " ") != "/opt/bin/espefuse.py" {
		t.Fatalf("from PATH: %v, %v", got, err)
	}
	// Next to the configured esptool, as pip and Espressif's release
	// archives install them.
	dir := t.TempDir()
	for _, f := range []string{"esptool.exe", "espefuse.exe", "esptool.py", "espefuse.py", "esptool", "espefuse"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for program, want := range map[string]string{
		filepath.Join(dir, "esptool.exe"): filepath.Join(dir, "espefuse.exe"),
		filepath.Join(dir, "esptool"):     filepath.Join(dir, "espefuse"),
		filepath.Join(dir, "esptool.py"):  "/opt/bin/python3 " + filepath.Join(dir, "espefuse.py"),
	} {
		if got, err := FindEspefuse(program); err != nil || strings.Join(got, " ") != want {
			t.Errorf("next to %s: %v, %v", program, got, err)
		}
	}
	// An esptool alone in its folder: espefuse from PATH.
	lone := filepath.Join(t.TempDir(), "esptool.exe")
	if err := os.WriteFile(lone, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := FindEspefuse(lone); err != nil || strings.Join(got, " ") != "/opt/bin/espefuse.py" {
		t.Fatalf("lone esptool: %v, %v", got, err)
	}
	lookPath = func(string) (string, error) { return "", errors.New("not found") }
	if _, err := FindEspefuse(lone); !errors.Is(err, ErrEspefuseNotFound) {
		t.Fatalf("nothing installed: %v", err)
	}
	if _, err := FindProgram("espsecure", ""); err == nil {
		t.Fatal("an unknown program was accepted")
	}
}

// fakeInstall copies this test binary as esptool and espefuse into a
// folder, as an installation of both.
func fakeInstall(t *testing.T) string {
	t.Helper()
	t.Setenv(envFake, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	dir := t.TempDir()
	for _, name := range []string{"esptool", "espefuse"} {
		if err := os.WriteFile(filepath.Join(dir, name+ext), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "esptool"+ext)
}

// Each run has a folder of its own: the inputs are put there, files the
// tool writes come back, and the folder is gone afterwards.
func TestRun(t *testing.T) {
	c := Config{Program: fakeInstall(t), Port: "COM7", Chip: "esp32s3"}
	src := filepath.Join(t.TempDir(), "upload-abc")
	if err := os.WriteFile(src, []byte("APP"), 0o644); err != nil {
		t.Fatal(err)
	}
	inputs := []Input{{Name: "app.bin", File: src}, {Name: "same.bin", File: src}}
	log, outs, err := c.Run(context.Background(), ProgramEspefuse, []string{"show", "app.bin", "read_flash", "0", "5", "dump.bin", "touch", "same.bin"}, inputs)
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if !strings.Contains(log, "espefuse v4.8.1") || !strings.Contains(log, "args: --port COM7 --chip esp32s3 show app.bin") ||
		!strings.Contains(log, "app.bin holds APP") {
		t.Fatalf("log:\n%s", log)
	}
	var names []string
	for _, o := range outs {
		names = append(names, fmt.Sprintf("%s=%s(%d)", o.Name, o.Data, o.Size))
	}
	if strings.Join(names, " ") != "dump.bin=FLASH(5) same.bin=CHANGED(7)" {
		t.Fatalf("outputs: %v", names)
	}
	var dir string
	for _, l := range strings.Split(log, "\n") {
		if d, ok := strings.CutPrefix(l, "dir: "); ok {
			dir = d
		}
	}
	if dir == "" {
		t.Fatalf("no folder in %s", log)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the run's folder is left: %v", err)
	}
	if b, _ := os.ReadFile(src); string(b) != "APP" {
		t.Fatalf("the upload itself was changed: %s", b)
	}

	// A failure returns what the tool printed and what it left.
	log, _, err = c.Run(context.Background(), ProgramEsptool, []string{"read_flash", "0", "5", "part.bin", "fail"}, nil)
	if err == nil || !strings.Contains(err.Error(), "esptool failed") || !strings.Contains(log, "Failed to connect") ||
		!strings.Contains(log, "--baud 460800") {
		t.Fatalf("failure: %v\n%s", err, log)
	}

	// Refused arguments and names never start the tool.
	for name, run := range map[string]func() error{
		"port": func() error {
			_, _, err := c.Run(context.Background(), ProgramEsptool, []string{"-p", "COM1"}, nil)
			return err
		},
		"bad name": func() error {
			_, _, err := c.Run(context.Background(), ProgramEsptool, nil, []Input{{Name: "../x", File: src}})
			return err
		},
		"same name": func() error {
			_, _, err := c.Run(context.Background(), ProgramEsptool, nil, slices.Repeat(inputs[:1], 2))
			return err
		},
		"no port": func() error {
			_, _, err := Config{Program: c.Program}.Run(context.Background(), ProgramEsptool, nil, nil)
			return err
		},
		"no program": func() error { _, _, err := c.Run(context.Background(), "espsecure", nil, nil); return err },
	} {
		if err := run(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
