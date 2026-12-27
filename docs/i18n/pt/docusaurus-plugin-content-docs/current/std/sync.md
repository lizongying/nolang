---
sidebar_position: 4.5
---

## Sincronização de threads (Sync)

`std/sync` fornece primitivas de sincronização para memória compartilhada entre threads de OS
`th`: mutex (`mutex`), variáveis de condição (`cond`), travas de leitura/escrita (`rwlock`),
semáforos contadores (`semaphore`) e travas de inicialização única (`once`).

Todo o estado fica em células `atomic.word` no heap (veja [Operações atômicas](atomic)); as
estruturas carregam apenas uma âncora de tempo de vida `[]i64` e um endereço `i64`. Ao passar a
estrutura a um procedimento `th` ou capturá-la em `th { ... }`, ela é copiada em profundidade,
mas o endereço permanece o mesmo — assim todos os threads acessam o mesmo estado de
sincronização.

> **Não usar através de processos filhos `pr`**: após o `fork` só sobrevive o thread chamador,
> deixando o estado das travas inconsistente.
>
> **Não disputar essas travas dentro de corrotinas `co`**: `co` é escalonamento cooperativo de
> thread único; um esperador girando em vazio trava o escalonador. Para cooperação entre
> corrotinas use `chan[T]`.

### Exemplo rápido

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

### mutex — trava de exclusão mútua

Mutex não reentrante, mantido por no máximo um thread por vez. A posse não é verificada; o
próprio detentor deve liberar.

```no
m = sync.new-mutex()
ok = m.try-lock()    ; tentar sem esperar; true=adquirido, false=ocupado
m.lock()             ; bloquear até adquirir
m.unlock()           ; liberar
```

`lock` primeiro sonda o estado apenas para leitura e depois faz o CAS (test-and-test-and-set);
após uma curta espera ativa, recua com sono exponencial.

### cond — variável de condição

Usada junto com um `mutex` (semântica Mesa: o chamador deve revalidar seu predicado em um laço).

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; libera m e espera; readquire m antes de retornar
}
; consumir ready ...
m.unlock()

c.signal()           ; acordar um único esperador mais antigo
c.broadcast()        ; acordar todos os esperadores atuais
```

- `cond.wait(m)` primeiro reserva uma senha de espera, depois libera `m`, espera a senha ser
  concedida e por fim readquire `m` antes de retornar.
- `cond.signal()` concede apenas a senha mais antiga ainda não concedida (acorda um esperador);
  `cond.broadcast()` concede todas as senhas reservadas.
- Chame `signal` / `broadcast` segurando o mesmo `mutex` para evitar corrida com a reserva de
  senha em `wait`.

### rwlock — trava de leitura/escrita

Vários leitores podem manter a trava de leitura ao mesmo tempo; a trava de escrita é exclusiva.
Escritores têm prioridade: quando um escritor espera, novos leitores entram na fila para que os
escritores não morram de fome. A palavra de estado guarda a contagem de leitores nos 61 bits
baixos, bit 61 = escritor esperando, bit 62 = escritor detentor.

```no
rw = sync.new-rwlock()
rw.read-lock()          ; adquirir trava de leitura (bloqueia até conseguir)
rw.try-read-lock()      ; tentar trava de leitura sem esperar (retorna bool)
rw.read-unlock()        ; liberar trava de leitura
rw.write-lock()         ; adquirir trava de escrita (bloqueia até todos os leitores saírem)
rw.try-write-lock()     ; tentar trava de escrita sem esperar (retorna bool)
rw.write-unlock()       ; liberar trava de escrita
```

### semaphore — semáforo contador

Mantém o número de permissões disponíveis: `acquire` toma uma (bloqueia se não houver nenhuma),
`release` devolve uma. Use para limitar quantos threads acessam um recurso ao mesmo tempo (limite
de concorrência).

```no
sem = sync.new-semaphore(2)   ; começar com 2 permissões (valor negativo vira 0)
sem.acquire()                 ; tomar uma permissão (bloqueia até conseguir)
ok = sem.try-acquire()        ; tentar sem esperar; true=adquirido
sem.release()                 ; devolver uma permissão e acordar esperadores
n = sem.count()               ; número atual de permissões disponíveis
```

### once — trava de inicialização única

Quando vários threads chamam `do` ao mesmo tempo, o callback de inicialização executa exatamente
uma vez; os demais chamadores bloqueiam até a inicialização terminar. O tipo do callback é o tipo
de função nomeado `once-cb = ()` (sem parâmetros e sem resultado); passe um nome de função comum.

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; trabalho de inicialização ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; a primeira chamada executa init e retorna true; depois false sem executar
done = o.is-done()      ; true=inicialização concluída
```

- Palavra de estado: `0` não executado, `1` em execução, `2` concluído. O thread que vence o CAS
  `0 → 1` executa o callback; os outros esperam `== 2`.
- O callback `f` não pode chamar `do` do mesmo `once` recursivamente (ficaria esperando por si
  mesmo).

### Veja também

- Sintaxe da linguagem e regras de threads `th`: [Sintaxe · Programação assíncrona](../lang/syntax.md)
- Primitivas atômicas subjacentes: [Operações atômicas](atomic)
- Testes de ponta a ponta: `tests/sync.no`, `test-std/src/sync.no`
