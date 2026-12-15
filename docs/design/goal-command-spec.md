---
description: "Specifica di implementazione del comando /goal in PicoClaw: loop persistente per sessione, giudice ausiliario, persistenza leggera ed event-driven."
---

# `/goal` — Specifica di implementazione per PicoClaw

## 1. Obiettivo

Implementare in PicoClaw un comando `/goal` che mantiene un obiettivo persistente
per sessione e fa continuare l'agente automaticamente finché il lavoro non è
completato.

Il modello è il "Ralph loop" di Hermes Agent, ma la realizzazione è **ridotta al
minimo** per rispettare i vincoli di PicoClaw:

- RAM minima: nessuna copia della cronologia, stato compatto, prompt brevi;
- CPU minima: nessun polling, nessun ticker, nessun loop di attesa;
- dipendenze: solo libreria standard Go e package interni già esistenti;
- flash: un solo file laterale piccolo per sessione, scritto solo quando cambia;
- codice: un package piccolo e senza astrazioni generiche.

### 1.1 Ambito della v1

La v1 implementa il nucleo:

- `/goal <testo>`
- `/goal -- <testo>`
- `/goal` / `/goal status`
- `/goal pause`
- `/goal resume [N]` / `/goal continue [N]`
- `/goal clear`
- giudice ausiliario con verdetti `done`, `continue`, `needs_user`, `blocked`
- budget di turni, fail-open con auto-pausa sui giudici rotti
- persistenza per sessione e sopravvivenza a `/resume`/riavvio
- continuazione automatica event-driven dopo ogni turno
- nessuna continuazione iniettata in un turno utente già attivo

### 1.2 Non obiettivi della v1

Non vengono portati da Hermes nella prima versione, per non gonfiare codice e
superficie d'attacco su hardware vincolato:

- quality gate shell e `--freeze` (hash di file/alberi)
- completion contract inline e `/goal draft`
- `/goal add|remove|subgoals`
- wait barrier su processi/sessioni/timer
- checker automatici a tempo per `needs_user`
- goal-mode delle card Kanban
- UI dedicate per canale/desktop

Sono elencati come estensioni opzionali nella sezione 14.

## 2. Comportamento utente

### 2.1 Comandi

| Comando | Comportamento |
|---|---|
| `/goal <testo>` | Imposta o sostituisce il goal e avvia subito un turno con `<testo>` come messaggio utente. |
| `/goal -- <testo>` | Imposta il goal letterale anche se inizia con una parola di controllo. |
| `/goal` o `/goal status` | Mostra stato, turni usati/budget, eventuale motivo di pausa. |
| `/goal pause` | Mette in pausa senza cancellare. |
| `/goal resume [N]` / `/goal continue [N]` | Riattiva, azzera `turns_used`, imposta il nuovo budget a `N` (1..1000) o riusa `max_turns`, e avvia subito la continuazione. |
| `/goal clear` | Cancella il goal e il file di stato; elimina eventuali continuazioni pendenti. |

Alias accettati per compatibilità: `unpause` = `resume`, `stop`/`done` esatti =
`clear`. `stop`/`done` con altro testo **non** sono controlli: diventano testo
del goal (come in Hermes), per non chiudere un goal per errore.

### 2.2 Parsing

Regole deterministiche, senza regex:

1. Estrarre l'argomento dopo `/<goal>` (gestendo `/goal@bot` tramite il parser
   comandi esistente).
2. Trim degli spazi.
3. Se inizia con `-- ` (o è esattamente `--`): il resto è testo letterale del
   goal.
4. Controlli esatti sull'argomento completo (case-insensitive):
   `""`, `status`, `show`, `pause`, `unpause`, `clear`, `stop`, `done`.
5. Verbi di controllo "non distruttivi" (`status`, `show`, `pause`, `resume`,
   `continue`, `unpause`): hanno precedenza anche con parole successive;
   il resto viene ignorato con una nota in risposta.
   Per `resume`/`continue`, se il resto è un intero con segno viene validato
   (1..1000); un intero fuori range è errore, non un resume senza argomento.
6. Qualsiasi altro testo è un nuovo goal.

Un goal vuoto è errore. Un goal oltre `goal.max_goal_chars` (default 1024 byte)
è rifiutato con messaggio esplicito: non viene troncato silenziosamente.

### 2.3 Risposte

Messaggi brevi, una riga ciascuno (i testi esatti sono in `pkg/goal/messages.go`):

- `⊙ Goal set (250-turn budget): <goal>`
- `⊙ Goal (active, 1/250 turns): <goal>`
- `⏸ Goal paused — <motivo> (3/250 turns): <goal>`
- `▶ Goal resumed — <N> turns available.`
- `✓ Goal cleared.`
- `No active goal. Set one with /goal <text>.`
- `✓ Goal achieved: <reason>` (notifica di stato)
- `↻ Continuing toward goal (1/250): <reason>` (solo con
  `goal.notify_continuations=true`)

### 2.4 Comando durante un turno attivo

PicoClaw rifiuta i comandi mutanti mentre un turno è in corso. Per `/goal` si
applica la stessa sicurezza, con una piccola eccezione per i controlli che
toccano solo lo stato del goal:

- **consentiti durante un turno attivo**: `/goal`/`status`, `/goal show`,
  `/goal pause`, `/goal clear` (hanno effetto sul turno in corso: il post-turn
  hook vedrà lo stato aggiornato e non giudicherà/continuerà);
- **rifiutati durante un turno attivo**: `/goal <nuovo testo>`,
  `/goal resume|continue [N]`, `/goal -- ...`, con il messaggio già usato da
  PicoClaw:
  `Command /goal is unavailable while a task is running. Use /stop to cancel the current task first.`
  (oppure un messaggio specifico che invita a `/stop`).

Implementazione: in `pkg/agent/agent_active_command.go`, prima del controllo
`def.ReadOnly`, caso speciale:
`if def.Name == "goal" && goal.IsSafeWhileBusy(arg) { esegui } else { rifiuta }`.
`IsSafeWhileBusy` accetta solo i verbi sopra.

`/goal` resta non `ReadOnly` nella definizione del registro comandi, così il
comportamento di default per i comandi mutanti non cambia.

## 3. Architettura e file

### 3.1 Package nuovi/modificati

| File | Ruolo |
|---|---|
| `pkg/goal/state.go` | `State`, enum di stato/pausa/verdetto, transizioni pure, codec JSON compatto |
| `pkg/goal/store.go` | `FileStore`: path per sessione, load con cap, save atomico, delete |
| `pkg/goal/command.go` | parser `/goal`, `IsSafeWhileBusy`, risultati del comando |
| `pkg/goal/judge.go` | prompt minimi, chiamata `providers.LLMProvider`, parsing verdetti |
| `pkg/goal/prompt.go` | template di continuazione e blocco blocker, funzioni di troncamento |
| `pkg/goal/messages.go` | stringhe utente |
| `pkg/agent/goal_runtime.go` | integrazione `AgentLoop`: single-flight, hook post-turno, kickoff, continuazione, notifiche |
| `pkg/commands/cmd_goal.go` | `Definition` per help/menu/Telegram e dispatch via `Runtime.GoalCommand` |
| `pkg/config/config.go` + `defaults.go` | `GoalConfig`, `AuxiliaryModels.GoalJudge`, default |
| `pkg/agent/agent_command.go` | intercetta `/goal`, sostituisce il prompt, pubblica ack, hook `/clear` |
| `pkg/agent/agent.go` | hook post-turno e dispatch continuazione |
| `pkg/agent/instance.go` | risoluzione del modello giudice (come `CompactionCandidates`) |
| `pkg/session/pruner` (o hook di cancellazione) | rimuove il file goal quando la sessione viene eliminata |

Nessun nuovo modulo in `go.mod`.

### 3.2 Flusso dati

```text
Messaggio /goal
  -> commands.Executor -> cmd_goal.go -> Runtime.GoalCommand
  -> pkg/goal.Parse + State
  -> FileStore.Save (1 file piccolo)
  -> AgentLoop sostituisce UserMessage con kickoff e continua il turno normale
  -> risposta finale pubblicata
  -> hook post-turno (solo se esiste un goal per la sessione)
  -> giudice ausiliario (1 chiamata LLM, prompt breve)
  -> apply verdict:
       done         -> salva done, notifica, stop
       continue     -> salva, accoda 1 continuazione (mai come steering)
       needs_user   -> salva paused/needs_user
       blocked      -> salva paused/blocked
       errore judge -> fail-open continue con contatori
```

## 4. Modello di stato

### 4.1 `State`

Campi minimi serializzati con `omitempty`:

```go
type State struct {
    Version       int    `json:"v"`
    Goal          string `json:"goal"`
    Status        string `json:"status"`        // active | paused | done
    PauseKind     string `json:"pause_kind,omitempty"` // user | budget | needs_user | blocked | judge_error | stopped
    PauseReason   string `json:"pause_reason,omitempty"`
    TurnsUsed     int    `json:"turns_used"`
    MaxTurns      int    `json:"max_turns"`
    CreatedAt     int64  `json:"created_at"`
    UpdatedAt     int64  `json:"updated_at"`
    Round         int    `json:"round"`
    LastVerdict   string `json:"last_verdict,omitempty"`
    LastReason    string `json:"last_reason,omitempty"`
    ParseFailures int    `json:"parse_failures,omitempty"`
    TransportFailures int `json:"transport_failures,omitempty"`
    BlockerChecks int    `json:"blocker_checks,omitempty"`
}
```

`Round` viene incrementato a ogni `set` e a ogni `resume` con reset del budget.
`CreatedAt` + `Round` identificano la generazione del goal: un giudice lento
che termina dopo un `set`, `clear` o `resume` non deve applicare il verdetto.

Vincoli di memoria: `Goal` massimo 1024 byte, `PauseReason`/`LastReason` massimi
256 byte, `PauseKind`/`LastVerdict` stringhe da un set chiuso. Trasformare tutti
i testi con `textutil.TruncateBytes`/`TruncateRunes` in modo UTF-8 safe già prima
di salvare.

### 4.2 Transizioni

| Evento | Da | A | Note |
|---|---|---|---|
| `/goal <testo>` | qualsiasi | active | `Round++`, reset turni/contatori, sostituisce il goal |
| `/goal pause` | active | paused/user | rimuove continuazione pendente |
| `/goal resume [N]` | paused (o active) | active | reset `TurnsUsed=0`, `Round++`, reset contatori/blocker, `MaxTurns=N` se dato |
| `/goal clear` | qualsiasi | eliminato | cancella file e runtime pending |
| turno completato | active | dipende dal verdetto | `TurnsUsed++` prima del giudizio |
| verdetto `done` | active | done | nessuna continuazione |
| verdetto `continue` | active | active oppure paused/budget | se `TurnsUsed >= MaxTurns` -> pausa budget |
| verdetto `needs_user` | active | paused/needs_user | `BlockerChecks=0` |
| verdetto `blocked` | active | paused/blocked | rispondere non riattiva |
| giudice fail-open | active | active (o pausa errore) | contatori; 3 parse o 5 trasporto consecutivi -> pausa |
| turno interrotto da `/stop` | active | paused/stopped | nessun giudizio |
| risposta utente dopo `needs_user` | paused/needs_user | active o resta paused | check blocker, max 3 miss; se ok prosegue senza reset budget |

Un goal `done` non si riattiva con `resume`: per ripartire serve un nuovo
`/goal <testo>` (errore esplicito).

### 4.3 Verdict handling

Ordine in `applyVerdict`:

1. `done`: `Status=done`, salva, notifica `✓ Goal achieved`.
2. `blocked`: `Status=paused`, `PauseKind=blocked`, salva, notifica.
3. `needs_user`: `Status=paused`, `PauseKind=needs_user`, salva, notifica.
4. `continue` (o fail-open):
   - aggiorna contatori parse/transport;
   - se `ParseFailures >= 3` -> pausa `judge_error` con hint config;
   - se `TransportFailures >= 5` -> pausa `judge_error` con hint config;
   - se `TurnsUsed >= MaxTurns` -> pausa `budget`;
   - altrimenti salva e restituisce il prompt di continuazione.

Un verdetto `done`/`blocked`/`needs_user` vince sempre sul budget: se l'ultimo
turno disponibile completa il goal, il goal è `done`.

## 5. Persistenza

### 5.1 Posizione e nome

```text
<agent-workspace>/state/goals/<sha256(canonical-session-key)>.json
```

- La directory è creata con permessi `0700`.
- Il file è scritto con permessi `0600`.
- Il nome è un hash SHA-256 esadecimale: nessun path derivato dall'utente,
  nessun problema con `:` o `/` nei session key legacy, lunghezza fissa.
- Prima di calcolare l'hash, risolvere alias e chiavi legacy con
  `MetadataAwareSessionStore.ResolveSessionKey` se disponibile.

### 5.2 Scrittura

- Usare `fileutil.WriteFileAtomic(path, data, 0o600)`.
- Se `cfg.Session.DurableWritesEnabled() == false`, usare
  `fileutil.WriteFileAtomicNoSync` per ridurre fsync e usura flash.
- Una sola scrittura per transizione; non riscrivere se lo stato non è cambiato.
- Non esiste un file indice globale e non si caricano tutti i goal all'avvio.

### 5.3 Lettura

- `os.Stat` come fast path: se il file non esiste, il turno non ha goal e non
  viene allocato nulla.
- Lettura con limite massimo 4096 byte (`io.LimitReader`); un file più grande o
  JSON invalido viene trattato come assente con un log warn, senza panic.
- `json.Unmarshal` in una `State` piccola; nessuna cronologia viene letta dal
  goal store.

### 5.4 Ciclo di vita

- `/goal clear`: `os.Remove` del file + reset dello stato runtime.
- `/clear` (pulizia conversazione): cancella anche il goal della sessione.
- Pruner/session delete: cancella il file goal della sessione eliminata.
- Compressione del contesto: il goal **non** dipende dalla cronologia e resta
  valido; se il contesto viene svuotato con `/clear`, vale la regola sopra.
- Scritture concorrenti: un mutex globale del servizio serializza load-modify-save
  (operazioni brevissime); il file viene sempre sostituito atomicamente.

## 6. Esecuzione e integrazione nell'AgentLoop

### 6.1 Comando e kickoff

In `AgentLoop.handleCommand`, il comando `/goal` passa dal normale registry
comandi. `Runtime` riceve un callback:

```go
GoalCommand func(ctx context.Context, arg string) (reply string, err error)
```

Il callback (costruito in `buildCommandsRuntime` con `opts`, `agent` e route):

1. chiama il `goal.Service` per la coppia `(agent.Workspace, sessionKey)`;
2. esegue parsing/transizione;
3. se il risultato è un kickoff (`set` o `resume` con prompt), salva il prompt
   in un campo privato di `processOptions` (`goalKickoff`) e restituisce solo
   l'ack;
4. altrimenti restituisce la risposta normale.

Dopo `executor.Execute`, in `handleCommand`:

- se `opts.goalKickoff != ""`:
  - pubblica l'ack come messaggio outbound sulla stessa route (helper leggero,
    best-effort; in caso di errore si logga e si prosegue);
  - sostituisce `opts.Dispatch.UserMessage = opts.goalKickoff`;
  - per un nuovo goal mantiene `opts.Dispatch.Media` (un `/goal` con foto/file
    come caption porta l'allegato nel kickoff); per `resume` azzera il media;
  - restituisce `("", false)` così `processMessage` prosegue nel normale
    `runAgentLoop` e il kickoff diventa un normale messaggio utente in storia;
  - il testo `/goal ...` non viene salvato nella cronologia.

Per i comandi di controllo senza kickoff il percorso resta quello normale
(`handled=true`, risposta come messaggio del comando).

### 6.2 Hook post-turno

Punti di aggancio:

- ogni turno root completato con risposta finale non vuota e stato
  `TurnEndStatusCompleted`;
- **dopo** che la risposta finale è stata consegnata/pubblicata sul bus, così le
  notifiche di stato (`✓ Goal achieved`, `⏸ ...`) non possono precederla;
- i turni falliti, vuoti, interrotti o `NoHistory` (heartbeat) non vengono
  giudicati;
- un turno interrotto da `/stop` (`TurnEndStatusAborted`) mette in pausa
  (`PauseKind=stopped`) un goal attivo, senza chiamare il giudice;
- un goal impostato durante il turno non giudica quel turno (in PicoClaw i
  comandi mutanti sono già rifiutati durante un turno attivo; la guardia resta
  per sicurezza).

Chiamata:

```go
goalSvc.AfterTurn(goal.TurnResult{
    AgentID:    agent.ID,
    Workspace:  agent.Workspace,
    SessionKey: canonicalKey,
    Route:      route, // channel/chat/context della conversazione
    UserText:   ts.userMessage, // serve per needs_user
    Response:   finalContent,
})
```

`AfterTurn` fa subito `os.Stat` sul file: se non c'è goal, ritorna senza
goroutine e senza allocazioni rilevanti. Se c'è un goal, passa a un'esecuzione
asincrona **single-flight per sessione** (sezione 6.6).

### 6.3 Valutazione

Per un goal `active`:

1. load con lock, verifica `Status == active`;
2. `TurnsUsed++`;
3. chiama il giudice (fuori dal lock);
4. ricontrolla lo stato: se `Round`/`CreatedAt`/`Status` sono cambiati durante
   la chiamata, scarta il verdetto (nessuna scrittura, nessuna continuazione);
5. applica il verdetto e salva;
6. se serve continuazione, chiede al dispatcher di accodarla.

Per un goal `paused` con `PauseKind == needs_user` e `BlockerChecks < 3`:

1. chiama il giudice con il goal derivato
   `The user has done or answered what this goal was waiting on: <PauseReason> (Goal: <Goal>)`
   e come evidenza `UserText` + `Response`;
2. se `done`: `Status=active`, `PauseKind=""`, `BlockerChecks=0`, salva SENZA
   azzerare `TurnsUsed`, poi accoda una continuazione;
3. altrimenti resta in pausa e incrementa `BlockerChecks`; a 3 miss resta in
   attesa finché non si usa `/goal resume` o un nuovo goal.

Il controllo del blocker su una risposta utente non consuma un turno del goal
(come in Hermes); il turno di continuazione che segue, se il blocker è chiarito,
lo consuma normalmente quando viene giudicato.

Per `paused` con altri `PauseKind` (`blocked`, `budget`, `user`, `stopped`,
`judge_error`): nessun giudizio, nessuna continuazione.

### 6.4 Prompt di continuazione

Prompt inviato come normale messaggio utente (nessuna modifica al system prompt,
nessun cambio toolset, prompt cache intatta):

```text
[Continuing toward your standing goal]
Goal: <goal>

Continue working toward this goal. Take the next concrete step.
If the goal is complete, state so explicitly with concrete evidence.
If you are blocked and need input from the user, say so clearly and stop.
```

Budget e limiti: il prompt usa lo `Goal` persistito (già ≤ 1024 byte); nessuna
copia della risposta precedente viene inclusa nel prompt di continuazione.

### 6.5 Dispatch della continuazione

Regola d'oro: **una continuazione non deve mai entrare nella steering queue di un
turno utente in corso**.

Implementazione minima:

- `AgentLoop.enqueueGoalContinuation(route, prompt, placeholder)` prova a
  reclamare la sessione in `activeTurnStates` con un placeholder, esattamente
  come fa `Run` per un inbound normale;
- se la sessione è libera: avvia il worker tramite l'helper estratto da `Run`
  (stesso semaforo `workerSem`, stessa pulizia, stesso `runTurnWithSteering`),
  con un `bus.InboundMessage` sintetico che porta `SessionKey`, `AgentID`,
  `Context` della route e `Content=prompt`, marcato come continuazione;
- se la sessione è occupata: salva il prompt in **un solo slot** `pending` del
  runtime per quella sessione (sostituisce un eventuale pending precedente, mai
  una coda illimitata) e ritorna;
- alla fine del worker/turno corrente, un flush prova a dispacciare il pending
  se il goal è ancora attivo; nessun timer e nessun polling;
- un messaggio sintetico marcato continuazione che arrivasse comunque a `Run`
  mentre la sessione è attiva viene scartato senza diventare steering.

### 6.6 Concorrenza e preemption

- **Single-flight per sessione**: `goal.Service` mantiene una mappa
  `map[string]*runtimeEntry` solo per le sessioni con una valutazione in corso o
  un pending. Nessuna goroutine per goal inattivo.
- Un solo giudice in volo per sessione. Se durante il giudizio arriva/termina un
  turno utente, il suo `AfterTurn` aggiorna il pending (un solo slot con
  l'ultimo turno) e ritorna.
- Quando il giudice in volo finisce:
  - applica il verdetto solo se lo stato non è cambiato (CAS su
    `CreatedAt`/`Round`/`Status`);
  - se esiste un turno più nuovo in pending o un turno attivo sulla sessione,
    **non** accoda la continuazione vecchia: il pending verrà valutato subito
    dopo, con lo stato aggiornato;
  - altrimenti accoda la continuazione e rilascia l'entry.
- Un messaggio utente reale ha priorità: se arriva mentre il giudice è in volo,
  il turno utente parte subito (PicoClaw non blocca l'inbound) e il verdetto
  vecchio non può sovrascrivere né accodare continuation contro il nuovo turno.
- `/goal pause`/`clear` concorrenti a un giudice: incrementano/eliminano la
  generazione; il giudice al ritorno scarta il verdetto.
- Pending e entry runtime vengono rimossi su clear/pause/done e alla chiusura
  dell'AgentLoop (`Close`), senza leak di goroutine.

## 7. Giudice ausiliario

### 7.1 Modello

- Slot di configurazione: `agents.defaults.auxiliary.goal_judge` (nome di una
  voce di `model_list`), con lo stesso meccanismo di `auxiliary.compaction`
  (`resolveAuxiliaryCandidates` in `pkg/agent/instance.go`).
- Se vuoto o non risolvibile: usa provider e modello dell'agente, come fa
  `compactionTarget`.
- Nessuna nuova factory di provider, nessuna dipendenza esterna: si usa
  `providers.LLMProvider.Chat(ctx, messages, nil, model, options)`.

Opzioni della chiamata (mappa piccola, creata solo durante la chiamata):

```go
options := map[string]any{
    "temperature": 0,
    "max_tokens":  cfg.Goal.JudgeMaxTokens, // default 256
}
```

Timeout: `context.WithTimeout(parent, time.Duration(cfg.Goal.JudgeTimeoutSeconds)*time.Second)`
default 30s. La chiamata gira in una goroutine solo per l'eval in volo, ma non
blocca mai la consegna della risposta dell'agente.

### 7.2 System prompt (compatto)

```text
You are a strict judge for an autonomous agent.
Given a goal and the agent's latest response, reply with ONLY one JSON object:
{"verdict":"done|continue|needs_user|blocked","reason":"one short sentence"}
- done: the response explicitly proves the goal is fully achieved.
- continue: work remains and the agent can take a concrete next step now.
- needs_user: only the user can unblock it (sign-in, secret, decision).
- blocked: the goal cannot be achieved as stated.
Be conservative: choose done only with explicit evidence, never just because
the response claims success. No markdown, no extra text.
```

### 7.3 User prompt (compatto)

```text
Goal:
<goal capped a cfg.Goal.MaxGoalChars>

Agent's latest response:
<response capped a 2048 byte, UTF-8 safe>

Is the goal satisfied? Reply with the JSON object only.
```

Nessun blocco di processi in background, delegazioni o tempo nella v1: riduce
token, RAM e latenza. I troncamenti usano `textutil.TruncateBytes` (nessuna
copia se il testo è già sotto il limite).

### 7.4 Parsing e fail-open

- Risposta vuota/non JSON/JSON non valido/oltre 8 KB: `parse_failed=true`,
  verdetto `continue`, motivo `judge returned unparseable output`.
- Accettata anche la forma legacy `{"done":true|false,"reason":"..."}`
  (`true -> done`, `false -> continue`).
- Verdetto sconosciuto -> `continue`.
- `wait` (se un modello lo restituisce) viene declassato a `continue` nella v1.
- Errori di provider/rete/timeout: `transport_failed=true`, verdetto
  `continue` (fail-open), motivo sintetico `judge error: <tipo>` senza includere
  body enormi o segreti.
- Contatori: `ParseFailures` si azzera su qualunque risposta parsabile (anche
  se il verdetto è `continue`), `TransportFailures` si azzera su qualunque
  risposta parsabile; 3 parse falliti consecutivi o 5 trasporto falliti
  consecutivi -> pausa `judge_error` con hint di configurazione.

## 8. Configurazione

In `config.json`, sotto `agents.defaults`:

```json
{
  "agents": {
    "defaults": {
      "goal": {
        "enabled": true,
        "max_turns": 250,
        "judge_timeout_seconds": 30,
        "judge_max_tokens": 256,
        "max_goal_chars": 1024,
        "notify_continuations": false
      },
      "auxiliary": {
        "goal_judge": "cheap-judge-model"
      }
    }
  }
}
```

Regole:

- `enabled` default `true` (usare `*bool` come `SessionConfig.DurableWrites` per
  distinguere assente da false); se false `/goal` risponde
  `Goals are disabled in config.` e il post-turn hook non legge nulla.
- `max_turns` default 250, clamp 1..1000; 0 -> default.
- `judge_timeout_seconds` default 30; `judge_max_tokens` default 256;
  `max_goal_chars` default 1024 (clamp minimo 64).
- Nessuna nuova env var obbligatoria; opzionalmente seguire lo stile esistente
  (`PICOCLAW_AGENTS_DEFAULTS_GOAL_MAX_TURNS`, ecc.).
- Config reload: i goal già creati conservano il proprio `MaxTurns` salvato; i
  nuovi goal usano il valore corrente.

## 9. Budget, memoria e CPU

### 9.1 RAM

| Voce | Limite |
|---|---|
| File di stato letto | max 4096 byte (buffer + struct) |
| Testo goal persistito | max 1024 byte |
| Snippet risposta al giudice | max 2048 byte |
| Prompt giudice totale | tipicamente < 4 KB transienti |
| Risposta giudice accettata | max 8192 byte |
| Heap extra per valutazione | obiettivo < 32 KB esclusi provider/HTTP |
| Stato in memoria a riposo | zero (nessuna cache di tutti i goal) |
| Entry runtime | solo sessioni con eval in volo/pending, rimossa subito |

### 9.2 CPU ed eventi

- Nessun ticker, nessun `time.Sleep` loop, nessun polling di file o processi.
- Trigger solo su eventi: comando `/goal` e fine turno.
- A riposo: 0 goroutine goal, 0 timer, 0 chiamate.
- Al massimo 1 giudice in volo per sessione; 1 goroutine short-lived per
  valutazione (termina subito dopo il salvataggio/dispatch).
- Parsing lineare nella lunghezza dell'argomento, senza regex né riflessione.

### 9.3 Flash e scritture

- Una scrittura atomica per transizione (set, pause, resume, clear, verdetto).
- Nessuna scrittura se il file non esiste e nessun goal è stato chiesto.
- Rispetto di `session.durable_writes` per saltare fsync su dispositivi
  flash-constrained.
- Rimozione file su clear/prune; nessun log o file di audit separato.

### 9.4 Dimensione codice (obiettivo)

- `pkg/goal` (senza test): ~600–800 righe Go.
- integrazione agent/commands/config: ~200 righe.
- test: ~700–1000 righe (table-driven).
- Nessuna dipendenza nuova in `go.mod`.

## 10. Sicurezza ed errori

- File di stato: directory `0700`, file `0600`, nome hash; nessun path traversal.
- Contenuto del goal e risposta vengono passati al provider come tutto il resto
  della conversazione: nessuna eccezione alla redaction esistente; i log usano
  troncamento e non loggano il prompt completo a livello info.
- Errori di salvataggio: il comando risponde con errore esplicito e non dichiara
  il goal impostato; l'ack di successo viene inviato solo dopo `Save` riuscito.
- File corrotto: warn e trattato come assente; un nuovo `/goal` lo sovrascrive.
- `/goal` non esegue comandi shell e non legge processi: la superficie di
  sicurezza è solo stato + una chiamata LLM con prompt limitato.
- Un goal `blocked` non viene mai riattivato da una risposta utente; serve
  `/goal resume` o un nuovo goal.
- Se il provider è irraggiungibile, il fail-open evita di bloccare il lavoro ma
  i contatori fermano il loop dopo 5 errori di trasporto.

## 11. Piani di test

### 11.1 Unit test `pkg/goal`

- parser: tabella comandi, `--`, parole di controllo con testo successivo,
  `resume 0/-1/1001/abc`, `clear foo` come goal letterale, goal vuoto, goal
  oltre limite, `/goal@bot`;
- transizioni: set/replace, pause/resume/clear, done, blocked, needs_user,
  budget, contatori parse/transport, CAS su Round/CreatedAt;
- store: round-trip JSON, file mancante, file corrotto, file >4 KB, permessi,
  path hash, delete;
- judge: parsing JSON valido, code fence, legacy `done`, verdetto sconosciuto,
  risposta vuota, oversize, timeout/errore provider, `wait -> continue`;
- prompt/troncamento UTF-8.

### 11.2 Test di integrazione agent

Con provider mock e bus di test:

- `/goal testo` imposta stato, pubblica ack, esegue un turno con `testo` come
  messaggio utente e NON salva `/goal testo` in cronologia;
- `/goal` con media conserva l'allegato; `/goal resume` non lo conserva;
- post-turn: `continue` accoda una continuazione; `done` ferma; budget pausa;
- al termine di un turno normale non parte nulla se non esiste un goal;
- `/goal pause` durante un turno attivo è consentito; il turno non viene
  giudicato e non parte la continuazione;
- `/goal nuovo` durante un turno attivo è rifiutato e non tocca il goal;
- `/stop` durante un turno con goal attivo mette in pausa;
- messaggio utente mentre il giudice è in volo: vince il turno utente, il
  verdetto vecchio non salva né accoda;
- continuazione mai iniettata nella steering queue di un turno attivo;
- restart: nuovo `AgentLoop` legge il file e `/goal status`/`/goal resume`
  funzionano;
- `/clear` cancella il goal;
- `needs_user`: check blocker su risposta utente, resume senza reset budget,
  stop dopo 3 miss;
- canale con comandi disabilitati: `/goal` risponde come gli altri comandi;
- config `enabled=false`, `max_turns` custom, `auxiliary.goal_judge` risolto.

### 11.3 Test non funzionali

- `go test -race` sui test di integrazione;
- benchmark `BenchmarkGoalParse`, `BenchmarkGoalStateJSON` e
  `BenchmarkGoalJudgePrompt` con `-benchmem`: verificare allocazioni contenute
  (obiettivo: parser < 1 KB/op, codec stato < 2 KB/op);
- test che a riposo non aumentino goroutine dopo N turni senza goal
  (`runtime.NumGoroutine` stabile);
- test che nessuna goroutine/timer resti dopo pause/clear/done/chiusura;
- verifica dimensione file di stato < 2 KB per un goal normale.

## 12. Criteri di accettazione

1. `/goal <testo>` avvia un turno e, dopo ogni turno, il giudice decide
   correttamente i quattro verdetti; `continue` produce una nuova continuazione
   automatica.
2. Il loop si ferma su `done`, budget esaurito, `/goal pause`, `/goal clear`,
   `needs_user`/`blocked`, o errore persistente del giudice.
3. Un messaggio utente reale non viene mai scavalcato da una continuazione
   accodata prima; nessuna continuazione viene iniettata in un turno attivo.
4. Il goal sopravvive a riavvio e `/resume`; `/clear` lo elimina.
5. A riposo non ci sono goroutine, timer o CPU dedicate al goal; il costo per
   turno senza goal è un solo `stat` del file (e nessuna decodifica).
6. Il codice non introduce dipendenze esterne e resta entro i budget di
   dimensione/RAM della sezione 9.
7. `/help` e i menu dei canali mostrano `/goal` automaticamente tramite il
   registry comandi; nessun codice per-canale.

## 13. Rischi e mitigazioni

| Rischio | Mitigazione |
|---|---|
| Giudice lento blocca la risposta | valutazione asincrona dopo la pubblicazione della risposta |
| Doppia continuazione | single-flight per sessione + CAS su round/created_at + slot pending unico |
| Continuazione iniettata come steering | dispatch diretto che reclama `activeTurnStates`; mai `PublishInbound` come messaggio normale durante un turno |
| Loop infinito/costi | budget `max_turns` + auto-pausa 3 parse/5 transport + fail-open |
| Flash wear | scrittura solo su transizione, `WriteFileAtomicNoSync` con durable_writes=false, file < 2 KB |
| Memoria su tanti goal | nessuna cache globale; load on demand; entry runtime rimosse subito |
| Prompt troppo grandi | tetti su goal (1024 B), risposta (2048 B), risposta giudice (8192 B), `max_tokens=256` |

## 14. Estensioni opzionali (dopo la v1)

Da valutare solo se richiesto, mantenendo gli stessi principi:

1. **Contratto inline**: 5 campi (`outcome`, `verification`, `constraints`,
   `boundaries`, `stop_when`), parser riga-per-riga, template giudice/continuazione
   alternativi; costo contenuto in `pkg/goal`.
2. **Subgoal**: lista corta (max 8, ogni 512 B) con `/goal add|remove|subgoals`.
3. **`/goal draft`**: stessa chiamata LLM del giudice con prompt diverso; nessuna
   nuova infrastruttura.
4. **`wait_for_seconds` / `needs_user` timer**: un solo timer one-shot per goal
   (non ticker), oppure riuso del servizio cron/timer esistente; persistenza
   della deadline e riarmo al boot solo per i goal con deadline futura.
5. **Wait su processo in background**: aggancio al callback di completamento
   già esistente di `ProcessSession` (`SetCompletion`/`StartNotify`) e al
   follow-up asincrono, senza polling.
6. **Quality gate**: solo se necessario; richiede esecuzione shell con i guard
   dell'ExecTool, timeout/retry e output tail; il freeze con hash di alberi
   grandi è da evitare sui target embedded o limitare a singoli file piccoli.
7. **Goal-mode Kanban**: riuso di `judge.go` nel worker Kanban, senza toccare il
   board dal `/goal` di sessione.
