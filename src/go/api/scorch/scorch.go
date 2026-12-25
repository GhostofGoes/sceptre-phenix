package scorch

import (
	"context"

	"phenix/api/config"
	"phenix/api/experiment"
	"phenix/store"
	ifaces "phenix/types/interfaces"
	"phenix/util/plog"
	"phenix/web/scorch"
)

func init() { //nolint:gochecknoinits // config hook
	config.RegisterConfigHook("Experiment", func(_ context.Context, stage string, c *store.Config) error {
		switch stage {
		case "update", "delete":
			scorch.DeletePipeline(c.Metadata.Name, -1, -1, false)
		}

		return nil
	})

	experiment.RegisterHook("start", func(_ string, name string) { // clear SCORCH pipeline on experiment start
		scorch.DeletePipeline(name, -1, -1, false)
	})

	experiment.RegisterHook("stop", func(_, name string) { dropRunRecord(name) })
}

// dropRunRecord drops the record of a SCORCH run from the stored status of
// the stopped experiment name. An experiment stop writes back the status that
// it read when it began, so the record of a run that the stop ended comes back
// with it.
func dropRunRecord(name string) {
	exp, err := experiment.Get(name)
	if err != nil {
		plog.Error(plog.TypeScorch, "reading stopped experiment to drop its Scorch run record", "exp", name, "err", err)

		return
	}

	if exp.Status.AppStatus()[appName] == nil {
		return
	}

	if err := exp.UpdateStatus(func(s ifaces.ExperimentStatus) { s.SetAppStatus(appName, nil) }); err != nil {
		plog.Error(plog.TypeScorch, "dropping Scorch run record of stopped experiment", "exp", name, "err", err)
	}
}
