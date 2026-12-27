---
sidebar_position: 4.5
---

## Thread-Synchronisation (Sync)

`std/sync` bietet Synchronisationsprimitive für Speicher, den `th`-OS-Threads gemeinsam nutzen:
Mutexe (`mutex`), Bedingungsvariablen (`cond`), Leser-Schreiber-Sperren (`rwlock`), zählende
Semaphore (`semaphore`) und einmalige Initialisierungslatches (`once`).

Der gesamte Zustand liegt in `atomic.word`-Zellen auf dem Heap (siehe
[Atomare Operationen](atomic)); die Strukturen selbst tragen nur einen `[]i64`-Lebensdaueranker
und eine `i64`-Adresse. Beim Übergeben an eine `th`-Prozedur oder beim Erfassen in
`th { ... }` wird die Struktur per Wert tiefkopiert, die Adresse bleibt jedoch gleich – alle
Threads treffen also denselben Synchronisationszustand.

> **Nicht über `pr`-Kindprozesse hinweg verwenden**: Nach `fork` überlebt nur der aufrufende
> Thread, sodass der Sperrzustand inkonsistent ist.
>
> **Diese Sperren nicht aus `co`-Coroutinen umkämpfen**: `co` ist ein einthreadiges kooperatives
> Scheduling; ein spinnender Wartender blockiert den Scheduler. Für Zusammenarbeit zwischen
> Coroutinen `chan[T]` verwenden.

### Kurzes Beispiel

```no
# std/sync
# std/atomic

m = sync.new-mutex()
counter = atomic.new(0)

bump = (m sync.mutex, c atomic.word, n i64) {
    i <- [0..n): {
        m.lock()
        v = atomic.load(c)
        nv = v + 1: {
            ok -> it

            -> v
        }
        atomic.store(c, nv)
        m.unlock()
    }
}

awy {
    8 * {
        th bump(m, counter, 1000)
    }
}
print(atomic.load(counter))   ; => 8000
```

### mutex — Ausschlusssperre

Nicht wiedereintrittsfähiges Mutex, das höchstens ein Thread gleichzeitig hält. Die Inhaberschaft
wird nicht geprüft; der Halter muss selbst freigeben.

```no
m = sync.new-mutex()
ok = m.try-lock()    ; ohne Warten versuchen; true=erworben, false=belegt
m.lock()             ; blockieren, bis erworben
m.unlock()           ; freigeben
```

`lock` prüft den Zustand zuerst schreibgeschützt und führt dann das CAS aus
(test-and-test-and-set); nach kurzem Busy-Wait folgt exponentielles Backoff per Sleep.

### cond — Bedingungsvariable

Zusammen mit einem `mutex` verwenden (Mesa-Semantik: der Aufrufer muss sein Prädikat in einer
Schleife erneut prüfen).

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; m freigeben und warten; m vor der Rückkehr wieder erwerben
}
; ready verbrauchen ...
m.unlock()

c.signal()           ; einen frühesten Wartenden wecken
c.broadcast()        ; alle aktuellen Wartenden wecken
```

- `cond.wait(m)` reserviert zuerst eine Wartemarke, gibt dann `m` frei, wartet darauf, dass die
  Marke freigegeben wird, und erwirbt zuletzt `m` wieder vor der Rückkehr.
- `cond.signal()` gibt nur die früheste noch nicht freigegebene Marke frei (weckt einen
  Wartenden); `cond.broadcast()` gibt alle reservierten Marken frei.
- `signal` / `broadcast` mit gehaltenem selben `mutex` aufrufen, um nicht mit der Markenreservierung
  in `wait` zu konkurrieren.

### rwlock — Leser-Schreiber-Sperre

Mehrere Leser können gleichzeitig die Lesesperre halten; die Schreibsperre ist exklusiv. Schreiber
haben Vorrang: Sobald ein Schreiber wartet, stellen sich neue Leser an, damit Schreiber nicht
verhungern. Das Zustandswort hält den Leserzähler in den unteren 61 Bit, Bit 61 = Schreiber
wartet, Bit 62 = Schreiber hält.

```no
rw = sync.new-rwlock()
rw.read-lock()          ; Lesesperre erwerben (blockiert bis erworben)
rw.try-read-lock()      ; Lesesperre ohne Warten versuchen (liefert bool)
rw.read-unlock()        ; Lesesperre freigeben
rw.write-lock()         ; Schreibsperre erwerben (blockiert bis alle Leser weg sind)
rw.try-write-lock()     ; Schreibsperre ohne Warten versuchen (liefert bool)
rw.write-unlock()       ; Schreibsperre freigeben
```

### semaphore — zählendes Semaphor

Verwaltet die Zahl verfügbarer Berechtigungen: `acquire` nimmt eine (blockiert, wenn keine
verfügbar ist), `release` gibt eine zurück. Damit lässt sich die Zahl gleichzeitig zugreifender
Threads auf eine Ressource begrenzen (Parallelitätsgrenze).

```no
sem = sync.new-semaphore(2)   ; mit 2 Berechtigungen starten (negative Werte werden 0)
sem.acquire()                 ; Berechtigung nehmen (blockiert bis erworben)
ok = sem.try-acquire()        ; ohne Warten versuchen; true=erworben
sem.release()                 ; Berechtigung zurückgeben und Wartende wecken
n = sem.count()               ; aktuelle Zahl verfügbarer Berechtigungen
```

### once — einmaliges Initialisierungslatch

Wenn viele Threads gleichzeitig `do` aufrufen, läuft der Initialisierungs-Callback genau einmal;
die übrigen Aufrufer blockieren, bis die Initialisierung abgeschlossen ist. Der Callback-Typ ist
der benannte Funktionstyp `once-cb = ()` (keine Parameter, kein Ergebnis); es wird ein normaler
Funktionsname übergeben.

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; Initialisierungsarbeit ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; erster Aufruf führt init aus und liefert true; danach false ohne Ausführung
done = o.is-done()      ; true=Initialisierung abgeschlossen
```

- Zustandswort: `0` nicht ausgeführt, `1` läuft, `2` fertig. Der Thread, der CAS `0 → 1` gewinnt,
  führt den Callback aus; die übrigen warten auf `== 2`.
- Der Callback `f` darf `do` desselben `once` nicht rekursiv aufrufen (er würde auf sich selbst
  warten).

### Siehe auch

- Sprachsyntax und `th`-Thread-Regeln: [Sprachsyntax · Asynchrone Programmierung](../lang/syntax.md)
- Zugrunde liegende atomare Primitive: [Atomare Operationen](atomic)
- End-to-End-Tests: `tests/sync.no`, `test-std/src/sync.no`
