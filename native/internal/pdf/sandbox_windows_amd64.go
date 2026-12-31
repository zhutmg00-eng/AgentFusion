package pdf

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Use a disposable AppContainer profile, no capabilities and no
// shared storage. The only ACL grant is RX on a private copy of the executable.
// Never retry without isolation. Only the two pipe ends cross the boundary.
func launch(root string) (*Document, error) {
	current, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return startWorker(root, current)
}

func startWorker(root, current string) (doc *Document, err error) {
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("数据目录无效")
	}
	dir, err := os.MkdirTemp(root, ".pdf-worker-")
	if err != nil {
		return nil, err
	}
	exe := filepath.Join(dir, "worker.exe")
	cleanup := func() { os.Remove(exe); os.Remove(dir) }
	defer func() {
		if doc == nil {
			cleanup()
		}
	}()
	src, err := os.Open(current)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	dst, err := os.OpenFile(exe, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	_, err = io.Copy(dst, src)
	closeErr := dst.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}

	name, _ := windows.UTF16PtrFromString("AgentFusion.PDF." + rand.Text())
	var sid *windows.SID
	create := windows.NewLazySystemDLL("userenv.dll").NewProc("CreateAppContainerProfile")
	hr, _, _ := create.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if int32(hr) < 0 {
		return nil, fmt.Errorf("AppContainer 0x%08x", uint32(hr))
	}
	defer windows.FreeSid(sid)
	destroy := windows.NewLazySystemDLL("userenv.dll").NewProc("DeleteAppContainerProfile")
	prevCleanup := cleanup
	cleanup = func() { prevCleanup(); destroy.Call(uintptr(unsafe.Pointer(name))) }
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;" + user.User.Sid.String() + ")(A;;FRFX;;;" + sid.String() + ")")
	if err != nil {
		return nil, err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	for _, path := range []string{dir, exe} {
		if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
			return nil, err
		}
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if doc == nil {
			windows.CloseHandle(job)
		}
	}()
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	info.BasicLimitInformation.ActiveProcessLimit = 1
	info.ProcessMemoryLimit = 512 << 20
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return nil, err
	}

	read, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer read.Close()
	defer func() {
		if doc == nil {
			in.Close()
		}
	}()
	out, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer write.Close()
	defer func() {
		if doc == nil {
			out.Close()
		}
	}()
	handles := [2]windows.Handle{windows.Handle(read.Fd()), windows.Handle(write.Fd())}
	for _, h := range handles {
		if err = windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return nil, err
		}
	}
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	if err = attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return nil, err
	}
	caps := struct {
		SID             *windows.SID
		Capabilities    *windows.SIDAndAttributes
		Count, Reserved uint32
	}{SID: sid}
	const securityCapabilities = 0x00020009
	if err = attrs.Update(securityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
		return nil, err
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[1], handles[1]
	si.ProcThreadAttributeList = attrs.List()
	var pi windows.ProcessInformation
	app, _ := windows.UTF16PtrFromString(exe)
	cmd, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, WorkerFlag}))
	wd, _ := windows.UTF16PtrFromString(dir)
	winDir, err := windows.GetWindowsDirectory()
	if err != nil {
		return nil, err
	}
	env, _ := windows.UTF16FromString("SystemRoot=" + winDir)
	for _, key := range []string{"LOCALAPPDATA", "USERPROFILE", "APPDATA", "TEMP", "TMP", "ProgramData", "windir", "ProgramFiles", "PUBLIC", "HOMEDRIVE", "HOMEPATH"} {
		e, _ := windows.UTF16FromString(key + "=" + os.Getenv(key))
		env = append(env, e...)
	}
	env = append(env, 0)
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW)
	err = windows.CreateProcess(app, cmd, nil, nil, true, flags, &env[0], wd, &si.StartupInfo, &pi)
	runtime.KeepAlive(attrs)
	if err != nil {
		return nil, fmt.Errorf("CreateProcess: %w", err)
	}
	defer windows.CloseHandle(pi.Thread)
	if err = windows.AssignProcessToJobObject(job, pi.Process); err == nil {
		_, err = windows.ResumeThread(pi.Thread)
	}
	if err != nil {
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Process)
		return nil, err
	}
	return &Document{in: in, out: out, stop: func() {
		windows.CloseHandle(job)
		windows.WaitForSingleObject(pi.Process, 3000)
		windows.CloseHandle(pi.Process)
		cleanup()
	}}, nil
}
