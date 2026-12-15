package locker

import (
	"context"
	stderrors "errors"
	"fmt"
	"sync"

	"github.com/sirupsen/logrus"
	etcdv3 "go.etcd.io/etcd/client/v3"

	"github.com/Scalingo/go-utils/errors/v3"
	"github.com/Scalingo/go-utils/logger"
	"github.com/Scalingo/link/v3/config"
	"github.com/Scalingo/link/v3/models"
)

var (
	// ErrInvalidEtcdState is an error returned by IsMaster when the key supposed to contain the lock does not exist
	ErrInvalidEtcdState = stderrors.New("invalid etcd state: key not found")

	// ErrNotMaster is an error returned by Unlock when we try to unlock an endpoint that belongs to someone else
	ErrNotMaster = stderrors.New("current host is not master of this lock")
)

type etcdLocker struct {
	kvEtcd            etcdv3.KV
	key               string
	config            config.Config
	endpoint          models.Endpoint
	leaseManager      EtcdLeaseManager
	leaseSubscriberID string
	lock              *sync.Mutex
}

// NewEtcdLocker return an implemtation of Locker based on the ETCD database
func NewEtcdLocker(config config.Config, etcd *etcdv3.Client, leaseManager EtcdLeaseManager, endpoint models.Endpoint, lockKey string) Locker {
	key := fmt.Sprintf("%s/default/%s", models.EtcdLinkDirectory, lockKey)
	return &etcdLocker{
		kvEtcd:       etcd,
		key:          key,
		config:       config,
		endpoint:     endpoint,
		leaseManager: leaseManager,
		lock:         &sync.Mutex{},
	}
}

func (l *etcdLocker) Refresh(ctx context.Context) error {
	l.lock.Lock()
	defer l.lock.Unlock()
	log := logger.Get(ctx)

	// If we are not subscribed to lease changes yet
	if l.leaseSubscriberID == "" {
		id, err := l.leaseManager.SubscribeToLeaseChange(ctx, l.leaseChanged)
		if err != nil {
			log.WithError(err).Error("fail to subscribe to lease manager, will retry next time")
		} else {
			l.leaseSubscriberID = id
		}
	}

	leaseID, err := l.leaseManager.GetLease(ctx)
	if err != nil {
		return errors.Wrap(ctx, err, "get lease ID")
	}

	// The goal of this transaction is to create the key with our leaseID only if this key does not exist
	// We use a transaction to make sure that concurrent tries won't interfere with each others.

	transactionCtx, cancel := context.WithTimeout(ctx, l.config.KeepAliveInterval)
	defer cancel()

	_, err = l.kvEtcd.Txn(transactionCtx).
		// If the key does not exists (createRevision == 0)
		If(etcdv3.Compare(etcdv3.CreateRevision(l.key), "=", 0)).
		// Create it with our leaseID
		Then(etcdv3.OpPut(l.key, l.config.Hostname, etcdv3.WithLease(leaseID))).
		Commit()
	if err != nil {
		// We got an error. Notify the lease manager that there might be an issue and send the error.
		leaseManagerErr := l.leaseManager.MarkLeaseAsDirty(ctx, leaseID)
		if leaseManagerErr != nil {
			log.WithError(leaseManagerErr).Error("Fail to mark lease as dirty")
		}
		return errors.Wrap(ctx, err, "refresh lock")
	}

	return nil
}

func (l *etcdLocker) Unlock(ctx context.Context) error {
	isMaster, err := l.IsMaster(ctx)
	if err != nil {
		return errors.Wrap(ctx, err, "check whether we are master")
	}

	if !isMaster {
		return ErrNotMaster
	}

	_, err = l.kvEtcd.Delete(ctx, l.key)
	if err != nil {
		return errors.Wrap(ctx, err, "unlock key")
	}
	return nil
}

func (l *etcdLocker) IsMaster(ctx context.Context) (bool, error) {
	// We do know that we are the master if:
	// - The key exist
	// - The lease associated to this key is our lease
	resp, err := l.kvEtcd.Get(ctx, l.key)
	if err != nil {
		return false, errors.Wrap(ctx, err, "get lock")
	}

	// This could be the cause of a failure. If no key exist, this mean that all leases are expired
	// Or that all manager decided to stop managing this key
	if len(resp.Kvs) != 1 {
		return false, ErrInvalidEtcdState
	}

	leaseID, err := l.leaseManager.GetLease(ctx)
	if err != nil {
		return false, errors.Wrap(ctx, err, "get current lease ID from manager")
	}

	return resp.Kvs[0].Lease == int64(leaseID), nil
}

func (l *etcdLocker) leaseChanged(ctx context.Context, oldLeaseID, newLeaseID etcdv3.LeaseID) {
	ctx, log := logger.WithStructToCtx(ctx, "endpoint", l.endpoint)
	log = log.WithFields(logrus.Fields{
		"oldLeaseID": oldLeaseID,
		"newLeaseID": newLeaseID,
	})

	log.Info("lease_id changed, regenerating keys")

	// if the lease did not exist previously we do not need to update it in database.
	if oldLeaseID == 0 {
		log.Info("Old lease ID was 0, ignoring...")
		return
	}

	_, err := l.kvEtcd.Txn(ctx).
		// If the key does exists (createRevision != 0)
		If(etcdv3.Compare(etcdv3.CreateRevision(l.key), "!=", 0),
			// And we had the lock previously
			etcdv3.Compare(etcdv3.LeaseValue(l.key), "=", oldLeaseID)).
		// Replace it with the newLease
		Then(etcdv3.OpPut(l.key, l.config.Hostname, etcdv3.WithLease(newLeaseID))).
		Commit()
	if err != nil {
		log.WithError(err).Errorf("Fail to change lease of key %s", l.key)
	}
}

// Stop will stop the lock we currently own. This will remove our lock if we are master and remove any subscription added to the lease manager
// If we fail to know if we are master or not, this will still try to delete the key (to prevent a situation where we could have the key indefinitely)
// This is a failsafe since we should have called Unlock() a long time before calling this method
func (l *etcdLocker) Stop(ctx context.Context) error {
	log := logger.Get(ctx)
	log.Info("Stopping the locker")

	// First remove the subscription, if it fails: continue
	if l.leaseSubscriberID != "" {
		err := l.leaseManager.UnsubscribeToLeaseChange(ctx, l.leaseSubscriberID)
		if err != nil {
			log.WithError(err).Error("fail to remove subscription on lease changes")
		}
	}

	// Then check if we currently are master. (if there are any error: we are master!)
	isMaster, err := l.IsMaster(ctx)
	// Here the ErrInvalidEtcdState is expected if we are the last node: since no other node had taken this lock, the key is not found leading to this error
	if err != nil && err != ErrInvalidEtcdState {
		log.WithError(err).Error("We do not know if we are master or not. In doubt, delete lock. This may trigger a failover")
		isMaster = true
	}

	log.Info("We were master, deleting lock")
	if isMaster {
		// If we are the key master we should remove the key. Overwise since the lease is always
		// refreshed, we will be master forever.
		_, err := l.kvEtcd.Delete(ctx, l.key)
		if err != nil {
			return errors.Wrap(ctx, err, "delete lock while stopping")
		}
	}

	return nil
}
