# Emergency-stop CLI

`mangest emergency-stop --data DIR --project ID --reason TEXT` engages an existing project's emergency stop while mangest is offline.

The command refuses missing data folders, invalid or unknown project IDs, and data folders locked by a running mangest. It creates no data folder, starts no service, contacts no host, and performs no release. It takes the same exclusive data-folder lock as `rotate-key`.

The database records the stop and audit event. Offline operation records actor `mangest`; it does not impersonate a user. The supplied reason is validated by the project service and survives database reopen.
