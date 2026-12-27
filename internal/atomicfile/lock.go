package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// lockTimeout bounds the wait for a lock. Holders only read, check and rename one file, so
// waiting longer means one is stuck.
const lockTimeout = 10 * time.Second

// errLocked is what tryLock returns while someone else holds the lock.
var errLocked = errors.New("locked")

// Lock takes the exclusive lock that guards a read-check-replace of path, waiting for any
// other holder, in this process or another. The lock is on <path>.lock, not path itself,
// which a rename replaces. The system releases it if the process dies; the empty file stays.
func Lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(lockTimeout); ; time.Sleep(5 * time.Millisecond) {
		err := tryLock(f)
		if err == nil {
			return func() { f.Close() }, nil // closing releases the lock
		}
		if !errors.Is(err, errLocked) {
			f.Close()
			return nil, fmt.Errorf("locking %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("%s is being changed by another process; try again", path)
		}
	}
}
