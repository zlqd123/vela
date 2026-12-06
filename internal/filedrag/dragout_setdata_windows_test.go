//go:build windows

package filedrag

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Keep the COM ABI regression in a child: a misaligned native callback can
// terminate the process instead of returning a recoverable Go error.
func TestDataObjectSetDataABI(t *testing.T) {
	const marker = "VELA_TEST_SETDATA_ABI_CHILD"
	if os.Getenv(marker) != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, executable, "-test.run=^TestDataObjectSetDataABI$", "-test.v")
		command.Env = append(os.Environ(), marker+"=1")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("native SetData callback failed: %v\n%s", err, output)
		}
		return
	}

	data := &dataObject{comObj: comObj{vtbl: &dataObjectVtbl[0]}}
	keep(&data.comObj, data)
	this := addressOf(data)
	defer objRelease(this, 0, 0)
	globalFlags := syscallProc("kernel32.dll", "GlobalFlags")
	for _, release := range []uintptr{0, 1} {
		t.Run(map[uintptr]string{0: "caller-owns", 1: "receiver-owns"}[release], func(t *testing.T) {
			handle := globalWords(t, []uint16{uint16(EffectCopy), 0})
			t.Cleanup(func() {
				if call(globalFlags, handle) != 0x8000 {
					call(globalFree, handle)
				}
			})
			format := formatEtc{format: 0xc123, aspect: dvaspectContent, index: -1, tyMed: tymedHglobal}
			originalFormat := format
			medium := stgMedium{tyMed: tymedHglobal, hGlobal: handle}
			originalMedium := medium
			// COM supplies this, FORMATETC*, STGMEDIUM*, BOOL in that order.
			if hr := vmethod(this, slotSetData, addressOf(&format), addressOf(&medium), release); hr != hrOK {
				t.Fatalf("SetData = %#x", hr)
			}
			if format != originalFormat {
				t.Fatal("SetData modified its FORMATETC argument")
			}
			freed := call(globalFlags, handle) == 0x8000
			if release == 0 && (freed || medium != originalMedium) {
				t.Fatal("SetData took ownership despite fRelease=FALSE")
			}
			if release != 0 && (!freed || medium != (stgMedium{})) {
				t.Fatal("SetData did not release the transferred medium")
			}
		})
	}
	format := hdropFormat
	if hr := vmethod(this, slotSetData, addressOf(&format), 0, 1); hr != hrPointer {
		t.Fatalf("SetData with null medium = %#x", hr)
	}
}
