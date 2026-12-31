package daemon

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// walletSignalsSupported enables the control option on this platform.
const walletSignalsSupported = true

// walletEvent is a control request received through a named event. Windows has
// no user signals.
type walletEvent string

// String and Signal implement os.Signal, so both platforms share the session
// code.
func (e walletEvent) String() string { return string(e) }
func (walletEvent) Signal()          {}

// walletEventName returns the public name of a control event.
func walletEventName(pid int, action string) string {
	return fmt.Sprintf(`Global\galbend-%d-wallet-%s`, pid, action)
}

// createWalletEvent creates an event that resets after each request. Only the
// current user, the system and the administrators can set it.
func createWalletEvent(action string) (windows.Handle, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return 0, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")(A;;GA;;;SY)(A;;GA;;;BA)")
	if err != nil {
		return 0, err
	}
	name, err := windows.UTF16PtrFromString(walletEventName(os.Getpid(), action))
	if err != nil {
		return 0, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	h, err := windows.CreateEvent(sa, 0, 0, name)
	// An existing event belongs to another program.
	if err != nil && h != 0 {
		windows.CloseHandle(h)
		h = 0
	}
	return h, err
}

// subscribeWalletSignals returns the control requests and a function to stop
// receiving them.
func subscribeWalletSignals() (<-chan os.Signal, func(), error) {
	actions := []string{"lock", "unlock"}
	var handles []windows.Handle
	closeAll := func() {
		for _, h := range handles {
			windows.CloseHandle(h)
		}
	}
	for _, action := range actions {
		h, err := createWalletEvent(action)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		handles = append(handles, h)
	}
	// The unnamed stop event goes last, so its index is above every action.
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		closeAll()
		return nil, nil, err
	}
	handles = append(handles, stop)
	ch := make(chan os.Signal, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			n, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
			if err != nil || n >= uint32(len(actions)) {
				return
			}
			// Like a signal, a request is lost if the buffer is full.
			select {
			case ch <- walletEvent(actions[n]):
			default:
			}
		}
	}()
	return ch, func() {
		// Close the handles only when nobody waits for them.
		windows.SetEvent(stop)
		<-done
		closeAll()
	}, nil
}

// walletSignalAction translates a request into an action.
func walletSignalAction(sig os.Signal) string {
	event, _ := sig.(walletEvent)
	return string(event)
}
