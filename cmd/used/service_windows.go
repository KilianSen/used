package main

import (
	"context"

	"golang.org/x/sys/windows/svc"

	"github.com/KilianSen/used/internal/power"
)

// serviceName is what `used install --system` registers.
const serviceName = "used"

func isService() bool {
	ok, _ := svc.IsWindowsService()
	return ok
}

// runService hands run to the service control manager: it runs until the
// service is stopped or the machine shuts down.
func runService(run func(context.Context) error) error {
	return svc.Run(serviceName, &handler{run: run})
}

type handler struct{ run func(context.Context) error }

func (h *handler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.run(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			cancel(nil)
			if err != nil {
				return true, 1 // non-zero exit: the recovery actions restart us
			}
			return false, 0
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				if c.Cmd == svc.Shutdown {
					cancel(power.ErrShutdown)
				} else {
					cancel(nil)
				}
				<-done //nolint:errcheck // stopping anyway
				return false, 0
			}
		}
	}
}
