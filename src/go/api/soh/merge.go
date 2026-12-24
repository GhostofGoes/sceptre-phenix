package soh

// mergeScoped returns the results of each host after a run that checked only
// the hosts of scope, from the results stored before it (previous) and the
// results of the run (fresh). A reachability result belongs to its source
// host, the host of its metadata: on each host, the results of a source in
// scope come from fresh and the others from previous. Every other result of a
// host in scope comes from fresh, and of another host from previous. A host
// left with no result is left out.
func mergeScoped(previous, fresh map[string]HostState, scope map[string]struct{}) map[string]HostState {
	merged := make(map[string]HostState, len(previous)+len(fresh))

	scoped := func(st State) bool {
		source, _ := st.Metadata[hostKey].(string)
		_, ok := scope[source]

		return ok
	}

	hosts := make(map[string]struct{}, len(previous)+len(fresh))
	for host := range previous {
		hosts[host] = struct{}{}
	}

	for host := range fresh {
		hosts[host] = struct{}{}
	}

	for host := range hosts {
		var h HostState

		if _, ok := scope[host]; ok {
			h = fresh[host]
		} else {
			h = previous[host]
		}

		var reach []State

		for _, st := range previous[host].Reachability {
			if !scoped(st) {
				reach = append(reach, st)
			}
		}

		for _, st := range fresh[host].Reachability {
			if scoped(st) {
				reach = append(reach, st)
			}
		}

		h.Hostname, h.Reachability = host, reach

		if h.CPULoad == "" && len(h.AllStates()) == 0 {
			continue
		}

		merged[host] = h
	}

	return merged
}
