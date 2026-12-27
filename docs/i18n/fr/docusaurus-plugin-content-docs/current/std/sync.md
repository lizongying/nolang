---
sidebar_position: 4.5
---

## Synchronisation de threads (Sync)

`std/sync` fournit des primitives de synchronisation pour la mémoire partagée entre threads OS
`th` : mutex (`mutex`), variables de condition (`cond`), verrous lecteur-écrivain (`rwlock`),
sémaphores à compteur (`semaphore`) et verrous d'initialisation unique (`once`).

Tout l'état réside dans des cellules `atomic.word` sur le tas (voir
[Opérations atomiques](atomic)) ; les structures ne portent qu'une ancre de durée de vie `[]i64`
et une adresse `i64`. Lors d'un passage à une procédure `th` ou d'une capture par `th { ... }`,
la structure est copiée en profondeur, mais l'adresse reste la même : tous les threads accèdent
donc au même état de synchronisation.

> **Ne pas utiliser à travers des processus enfants `pr`** : après `fork`, seul le thread appelant
> subsiste, l'état des verrous est incohérent.
>
> **Ne pas entrer en compétition sur ces verrous depuis des coroutines `co`** : `co` est un
> ordonnancement coopératif mono-thread ; un attendeur qui tourne en boucle bloque
> l'ordonnanceur. Pour coopérer entre coroutines, utilisez `chan[T]`.

### Exemple rapide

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

### mutex — verrou d'exclusion mutuelle

Mutex non réentrant, détenu par au plus un thread à la fois. La propriété n'est pas vérifiée ;
le détenteur doit le libérer lui-même.

```no
m = sync.new-mutex()
ok = m.try-lock()    ; tenter sans attendre ; true=acquis, false=occupé
m.lock()             ; bloquer jusqu'à l'acquisition
m.unlock()           ; libérer
```

`lock` sonde d'abord l'état en lecture seule puis effectue le CAS (test-and-test-and-set) ; en
cas d'échec, il fait une courte attente active puis un backoff exponentiel par sommeil.

### cond — variable de condition

S'utilise avec un `mutex` (sémantique Mesa : l'appelant doit revérifier son prédicat dans une
boucle).

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; libère m et attend ; réacquiert m avant de revenir
}
; consommer ready ...
m.unlock()

c.signal()           ; réveiller un seul attendeur le plus ancien
c.broadcast()        ; réveiller tous les attendeurs actuels
```

- `cond.wait(m)` réserve d'abord un ticket d'attente, libère `m`, attend que le ticket soit
  accordé, puis réacquiert `m` avant de revenir.
- `cond.signal()` n'accorde que le plus ancien ticket non accordé (réveille un seul attendeur) ;
  `cond.broadcast()` accorde tous les tickets réservés.
- Appelez `signal` / `broadcast` en détenant le même `mutex` pour éviter la course avec la
  réservation de ticket dans `wait`.

### rwlock — verrou lecteur-écrivain

Plusieurs lecteurs peuvent détenir le verrou de lecture simultanément ; le verrou d'écriture est
exclusif. Les écrivains sont prioritaires : dès qu'un écrivain attend, les nouveaux lecteurs
patientent pour qu'aucun écrivain n'affame. Le mot d'état garde le compteur de lecteurs dans ses
61 bits bas, bit 61 = écrivain en attente, bit 62 = écrivain détenteur.

```no
rw = sync.new-rwlock()
rw.read-lock()          ; acquérir le verrou de lecture (bloque jusqu'au succès)
rw.try-read-lock()      ; tenter le verrou de lecture sans attendre (renvoie bool)
rw.read-unlock()        ; libérer le verrou de lecture
rw.write-lock()         ; acquérir le verrou d'écriture (bloque jusqu'à ce que les lecteurs partent)
rw.try-write-lock()     ; tenter le verrou d'écriture sans attendre (renvoie bool)
rw.write-unlock()       ; libérer le verrou d'écriture
```

### semaphore — sémaphore à compteur

Maintient le nombre de permissions disponibles : `acquire` en prend une (bloque s'il n'y en a
aucune), `release` en rend une. Utile pour limiter le nombre de threads accédant simultanément à
une ressource (plafond de concurrence).

```no
sem = sync.new-semaphore(2)   ; démarrer avec 2 permissions (une valeur négative devient 0)
sem.acquire()                 ; prendre une permission (bloque jusqu'au succès)
ok = sem.try-acquire()        ; tenter sans attendre ; true=acquis
sem.release()                 ; rendre une permission et réveiller les attendeurs
n = sem.count()               ; nombre actuel de permissions disponibles
```

### once — verrou d'initialisation unique

Quand plusieurs threads appellent `do` simultanément, le rappel d'initialisation s'exécute
exactement une fois ; les autres appelants bloquent jusqu'à la fin de l'initialisation. Le type
du rappel est le type de fonction nommé `once-cb = ()` (aucun paramètre, aucun résultat) ; on
passe un nom de fonction ordinaire.

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; travail d'initialisation ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; le premier appel exécute init et renvoie true ; ensuite false sans exécuter
done = o.is-done()      ; true=initialisation terminée
```

- Mot d'état : `0` non exécuté, `1` en cours, `2` terminé. Le thread qui gagne le CAS `0 → 1`
  exécute le rappel ; les autres attendent `== 2`.
- Le rappel `f` ne doit pas rappeler `do` du même `once` récursivement (il s'attendrait lui-même).

### Voir aussi

- Syntaxe du langage et règles des threads `th` : [Syntaxe · Programmation asynchrone](../lang/syntax.md)
- Primitives atomiques sous-jacentes : [Opérations atomiques](atomic)
- Tests de bout en bout : `tests/sync.no`, `test-std/src/sync.no`
