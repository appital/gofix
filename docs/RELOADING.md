# Loading and reloading settings

An Acceptor or Initiator loads its settings from the `SettingsSource` passed
to `NewAcceptor` or `NewInitiator`:

```go
type SettingsSource func(ctx context.Context) (*Settings, error)
```

The engine calls it from `Run`, to load the settings it starts with, and from
each `Reload`, to load the settings to change to. It never calls it from the
constructor. A source that reads a database can therefore be a method or a
closure, and the first load happens inside `Run(ctx)` like the rest of the
engine's life:

```go
acceptor, err := gofix.NewAcceptor(app, storeFactory, loadSettingsFromDB, logFactory)
if err != nil {
	return err
}

g, ctx := errgroup.WithContext(ctx)
g.Go(func() error { return acceptor.Run(ctx) })

// From the admin API, after a session has been changed in the database:
reloadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
defer cancel()
return acceptor.Reload(reloadCtx)
```

For settings kept in a settings file, use `gofix.FileSettings(path)`. It reads
the file with `ParseSettings` on every load, so `Run` reports a file that is
missing or cannot be parsed, and `Reload`, called for example when the process
receives SIGHUP, applies the changes made to the file since.

For settings that are already loaded and do not change, such as those parsed
from an `io.Reader` with `ParseSettings`, use `gofix.StaticSettings(settings)`.

A source can also change the settings it loads before returning them, for
example to take some sessions offline. Use `Settings.RemoveSession` to drop a
session, rather than copying the sessions to keep into a new `Settings`, which
would lose the global settings, and with them engine settings such as TLS:

```go
func enabledSessions(path string, disabled func(gofix.SessionID) bool) gofix.SettingsSource {
	load := gofix.FileSettings(path)
	return func(ctx context.Context) (*gofix.Settings, error) {
		settings, err := load(ctx)
		if err != nil {
			return nil, err
		}
		for sessionID := range settings.SessionSettings() {
			if disabled(sessionID) {
				settings.RemoveSession(sessionID)
			}
		}
		return settings, nil
	}
}
```

`Reload` then stops the sessions the source no longer returns and leaves the
rest connected.

## A source must not have side effects

A source should only read the settings and return them. It must not change
anything outside the engine, such as marking sessions as applied in a
database, consuming a queue of changes, or telling another system that a
session is live. Returning settings does not mean the engine uses them:
`Run` and `Reload` reject the whole set if any part of it fails, as described
in [All or nothing](#all-or-nothing), and give up if their context is done
while the source is loading. The engine is then left as it was, but anything
the source changed is not undone.

The engine may also call the source any number of times: `Run` can be called
again after it fails, and `Reload` whenever the caller likes. Calling the source
twice with nothing changed in between should return the same settings and
change nothing.

Do anything that should follow a change of settings in the code that calls
`Run` or `Reload`, once it has their result:

```go
if err := acceptor.Reload(reloadCtx); err != nil {
	return err // Nothing to record: the change may not have been applied.
}
return markSessionsApplied(ctx, db)
```

`Reload` can also return an error after applying the change, for example when
its context is done while sessions are logging out, so a caller that records
what is running should check the error, and the `Registry`, rather than
assume.

## What Run does

`Run` calls the source with its context, creates the global log, then creates,
registers and starts every session in the settings, as `Reload` does for a
session it adds. If the source returns an error, or any session cannot be
created, `Run` returns the error, leaving nothing registered or running, and
can be called again, which loads the settings again. `Run` does not retry by
itself. If its context is done before it has started, for example while the
source is loading, `Run` returns the context's error, whatever error the
source returns.

No session exists, and none is in the `Registry`, until `Run` has created
them, so a bad setting is reported by `Run` and not by the constructor.
`Ready()`, on both `Acceptor` and `Initiator`, returns a channel that is
closed once the sessions are registered and started, and an acceptor is
listening.

## What Reload does

`Reload` calls the source with its context, then compares each session's
effective settings, meaning the global settings with the session's own on top,
with those of the session that is running:

| Session                          | What happens                                                                                                                                        |
| -------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| Only in the new settings         | It is created, registered and started. An initiator connects it. An acceptor opens a listener for its port if no other session uses it.             |
| Only in the old settings         | It is logged out, disconnected and unregistered. An acceptor closes its listener if no session uses it any more, unless `DynamicSessions` is set. Its store is closed but not reset, and its log is closed. |
| In both, with different settings | It is stopped as if it had been removed, then started with the new settings. It keeps its store, so its sequence numbers carry over. Its store settings cannot change; see below. |
| In both, with the same settings  | It is left alone and stays connected.                                                                                                               |

A change to a global setting changes the effective settings of every session that does not override it, so all of those sessions are restarted.

The engine passes each new session's effective settings to the `MessageStoreFactory`, and each new or restarted session's to the `LogFactory`, so the built-in file and SQL stores and logs, and custom factories that read the settings they are given, work for sessions that were not in the settings the engine started with.

The global log is created once, by `Run`, which passes `LogFactory.Create` the global settings it loaded. `Reload` does not recreate it, so a change to a global log setting such as `FileLogPath` applies to the sessions that inherit it, but the global log stays where it is.

Sessions an acceptor creates for `DynamicSessions` are not in the settings, so `Reload` leaves them alone. They can log on through any port the acceptor listens on, so with `DynamicSessions` set, `Reload` opens listeners for new ports but never closes one; the acceptor keeps listening on them until `Run` returns. Dynamic sessions created after a `Reload` take its global settings.

## All or nothing

The settings are loaded, every new and changed session is built, an acceptor opens every new listener, and every new session is registered, before anything is stopped. If any of that fails, for example because the source returns an error, or because of a bad setting, a port in use or a SessionID that is already registered, `Reload` returns the error and the running sessions are untouched.

A restarted session is registered again only once the session it replaces has stopped. If that fails, for example because another engine sharing the registry has registered its SessionID in the meantime, the session stays stopped, `Reload` returns the error, and the next `Reload` starts it as a new session.

## Store settings

A restarted session keeps the store of the session it replaces, so the settings the built-in stores read cannot change for it: `FileStorePath`, `FileStoreSync`, `SQLStoreDriver`, `SQLStoreDataSourceName`, `SQLStoreConnMaxLifetime`, `SQLStoreMessagesTableName` and `SQLStoreSessionsTableName`. If the new settings change any of them for a session that is in both, `Reload` returns an error and changes nothing.

To move a session to a new store, remove it with one `Reload` and add it back with the next. It then gets a store from the `MessageStoreFactory`, with whatever sequence numbers are at the new location, so copy the store there first if they must carry over.

A custom `MessageStoreFactory` may read other settings. `Reload` does not know about those, and a restarted session keeps its store even if they change.

## Engine-level settings

Some of an acceptor's global settings configure the acceptor rather than its sessions, and are read only once:

- `SocketAcceptHost`
- `UseTCPProxy`
- `MaxMessageSize`
- `SocketReadTimeout`
- `DynamicSessions` and `DynamicQualifier`
- `RedactedTags`, which also redacts the acceptor's global log
- The TLS settings: `SocketUseSSL`, `SocketServerName`,
  `SocketInsecureSkipVerify`, `SocketPrivateKeyFile`, `SocketCertificateFile`,
  `SocketPrivateKeyBytes`, `SocketCertificateBytes`, `SocketCAFile`,
  `SocketCABytes`, `SocketMinimumTLSVersion` and `SocketCurvePreferences`

If the new global settings change any of these, `Reload` returns an error and changes nothing. To change them, cancel the acceptor's `Run` and run a new acceptor. A session can still set `MaxMessageSize` or `RedactedTags` for itself, and changing it there restarts only that session.

An initiator has no engine-level settings.

## Timing out

The context passed to `Reload` is passed to the source, and limits how long `Reload` waits for sessions to log out. Once it is done, the sessions still waiting for their Logout to be acknowledged are disconnected without waiting further, and `Reload` returns the context's error, having still applied the whole change.

## Calling Reload

- Calls to `Reload` run one at a time.
- Called before `Run` has started the engine, `Reload` returns an error
  without calling the source, since `Run` loads the settings itself. Wait for
  `Ready()` first.
- Called once `Run` has begun to shut down, `Reload` returns an error.
- A failed `Reload` does not make `Run` return.
- Each session `Reload` starts calls `OnCreate` before it runs, and `Reload`
  returns once each has. Other calls to `Reload` are not kept waiting while
  `OnCreate` runs, so `OnCreate`, like the other `Application` callbacks, may
  call `Reload`. A callback must not use `Reload` to stop the session it was
  called for, though, since `Reload` then waits for the callback to return.
- The engine copies the `*Settings` the source returns, so the source may
  return the same `Settings` each time and change them between calls, but not
  while the engine is calling it. With `StaticSettings`, `Reload` applies the
  changes made to the settings since they were last loaded.
- The engine does not watch the source. Call `Reload` when the settings have
  changed.
