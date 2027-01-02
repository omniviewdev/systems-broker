`linkmeasure.sh` measures the SSH samples of the link scheduler on an emulated link (800 ms, 0.9 Mbit/s; `DELAY`, `RATE`): seconds to Constrained direct and through a jump host, an action during a broker upload, the upload's rate samples, and the lost samples of one dead connection.
It needs no root: a user, mount and network namespace with netem (`unshare`, `ip`, `tc`, `chroot`); the tests skip unless `LINKMEASURE=1`, which only the script sets.
Run it through the machine's quiet-run wrapper while nothing else measures, and read the lines `RESULT` and `sample`.
