package cmds

import (
	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/poller"
	"github.com/AtomiCloud/nitroso-tin/lib/pool"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// newTokenPool is the read-only view of the userData pool the job creator picks from. Dead
// accounts are skipped only with poller.skipDeadSessions on (the markers live in the live redis).
func newTokenPool(state *State, main, live *otelredis.OtelRedis) *pool.Pool {
	enc := encryptor.NewSymEncryptor[string](state.Config.Encryptor.Key, state.Logger)
	p := pool.New(nil, main, state.Logger, state.Config.Pool.Key, enc, nil)
	if state.Config.Poller.SkipDeadSessions {
		p.WithHealth(live)
	}
	return &p
}

// newHeliumJobCreator builds the pollee job creator with the switches from the config.
func newHeliumJobCreator(state *State, clientset *kubernetes.Clientset, podName string, podUID types.UID, p *pool.Pool) *poller.HeliumJobCreator {
	return poller.NewHeliumJobCreator(clientset, state.Config.Poller.Pollee, state.Config.App, state.Logger,
		podName, podUID, p, state.Config.Poller.ShardSize, state.Config.Poller.SealSessions)
}
