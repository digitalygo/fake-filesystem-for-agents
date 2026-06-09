# Specifiche aggiornate dei comandi del filesystem virtuale per agenti

## Scopo del documento

Questo documento definisce il comportamento dei comandi del filesystem virtuale utilizzato dagli agenti e dai servizi interni (Envai, workflow, ecc.), con le seguenti caratteristiche vincolanti:

- **Input**: sempre e solo path assolute in stile POSIX (es. `/envai/projects/demo/readme.md`), mai ID interni.
- **Output**: ogni comando restituisce un JSON che contiene almeno una chiave `response` con una stringa che rispecchia il più possibile l’output di un comando POSIX equivalente (es. output di `ls`, `tree`, messaggi di errore stile shell).[^1][^2]
- **Astrazione di storage**: nessun comando espone riferimenti a S3 (bucket, key, endpoint); questi dettagli restano interni al proxy.

## Comandi supportati

Comandi previsti:

- `ls`
- `read_file`
- `touch`
- `rm`
- `cp`
- `mv`
- `mkdir`
- `tree`
- `edit_file`
- `get_file_binary`
- `write_file`
- `glob`
- `grep`
- `get_file_metadata`

Tutti i comandi:

- ricevono un input con path assolute;
- possono accettare parametri aggiuntivi (opzioni) in JSON, ma la semantica primaria è quella del comando POSIX di riferimento.[^3][^4][^1]

## Comando `ls`

### Scopo del comando `ls`

Elencare il contenuto di una directory, analogamente a `ls` su sistemi Unix.[^2][^1]

### Input del comando `ls`

- `path`: path assoluta della directory da elencare.

### Comportamento del comando `ls`

- Se `path` è una directory esistente, il comando restituisce in `response` una stringa formattata come l’output di `ls` (lista di nomi, eventualmente su più colonne o una per riga, secondo una convenzione stabile).
- Se `path` è un file, l’output è equivalente a `ls /path/to/file` (mostra solo quel file) oppure un messaggio di errore coerente, da definire e mantenere consistente.
- Se `path` non esiste, `response` contiene un messaggio d’errore nello stile di shell (es. "ls: cannot access '/foo': No such file or directory").

## Comando `read_file`

### Scopo del comando `read_file`

Leggere il contenuto testuale di un file (preso dalla colonna testuale in DB), con supporto a limiti di righe per proteggere il modello LLM.

### Input del comando `read_file`

- `path`: path assoluta del file.
- `from` (opzionale): indice di riga iniziale (convenzione consigliata: 0‑based o 1‑based, da fissare e documentare).
- `to` (opzionale): indice di riga finale.

### Comportamento del comando `read_file`

- Se `from` e `to` **non** sono specificati:
  - il comando legge il contenuto testuale dal DB, lo spezza in righe e restituisce **solo le prime N righe** (es. 1000) in `response` come un blocco di testo continuo;
  - aggiunge un’informazione testuale in coda (o una breve nota iniziale) che indica chiaramente che il contenuto è tronco (es. "[output truncated after 1000 lines]").
- Se `from`/`to` sono specificati:
  - restituisce in `response` solo le righe richieste;
  - se l’intervallo supera la lunghezza del file, tronca al massimo disponibile.
- Se il file non ha contenuto testuale (soltanto binario), `response` contiene un errore comprensibile (es. "read_file: '/foo.bin' is not a text file").

## Comando `touch`

### Scopo del comando `touch`

Creare un file vuoto o aggiornare il timestamp di un file esistente, come `touch`.[^5][^3]

### Input del comando `touch`

- `path`: path assoluta del file.

### Comportamento del comando `touch`

- Se il file non esiste:
  - crea un nuovo nodo di tipo `file` con contenuto testuale vuoto e metadati di creazione;
  - crea opzionalmente le directory intermedie solo se previsto dalla policy (altrimenti errore stile "No such file or directory").
- Se il file esiste:
  - aggiorna il timestamp di modifica.

La `response` può essere vuota (successo silenzioso come in POSIX) o contenere una breve conferma; gli errori replicano il tono POSIX.

## Comando `rm`

### Scopo del comando `rm`

Rimuovere file o directory (eventualmente ricorsivamente), come `rm`.[^1][^3]

### Input del comando `rm`

- `path`: path assoluta.
- `recursive` (opzionale): se true, consente la rimozione ricorsiva di directory.

### Comportamento del comando `rm`

- File:
  - elimina il nodo in DB e il contenuto associato;
  - `response` è vuota o con messaggio minimale.
- Directory:
  - se `recursive=false` e la directory non è vuota, `response` contiene un messaggio tipo "rm: cannot remove '/dir': Directory not empty";
  - se `recursive=true`, elimina l’intero sotto‑albero.

## Comando `cp`

### Scopo del comando `cp`

Copiare file o directory, come `cp`.[^3][^1]

### Input del comando `cp`

- `source`: path assoluta di origine.
- `destination`: path assoluta di destinazione.

### Comportamento del comando `cp`

- File → file:
  - crea o sovrascrive il file destinazione secondo policy (overwrite o errore se esiste);
  - copia sia il contenuto testuale (DB) sia il contenuto binario (storage), se presenti.
- Directory → directory:
  - copia tutti i nodi del sotto‑albero e i relativi contenuti;
  - la semantica di overwrite/merge deve essere definita e mantenuta coerente.

`response` è tipicamente vuota o con messaggio sintetico in caso di errore.

## Comando `mv`

### Scopo del comando `mv`

Spostare o rinominare file e directory, come `mv`.[^1][^3]

### Input del comando `mv`

- `source`: path assoluta di origine.
- `destination`: path assoluta di destinazione.

### Comportamento del comando `mv`

- File:
  - aggiorna il path del nodo e la relativa associazione di storage;
  - comportamenti su esistenza del target (overwrite o errore) seguono `cp`.
- Directory:
  - aggiorna i path di tutti i nodi del sotto‑albero;
  - garantisce che l’operazione sia logicamente atomica o documenta eventuali limiti.

`response` rimane nello stile di `mv` POSIX.

## Comando `mkdir`

### Scopo del comando `mkdir`

Creare directory (e opzionalmente sotto‑directory intermedie), come `mkdir`.[^3][^1]

### Input del comando `mkdir`

- `path`: path assoluta della directory da creare.
- `parents` (opzionale, boolean): se true, crea tutte le directory intermedie mancanti (equivalente a `mkdir -p`).

### Comportamento del comando `mkdir`

- Se la directory non esiste:
  - crea il nodo `folder` corrispondente e, se `parents=true`, anche i genitori mancanti.
- Se la directory esiste:
  - con `parents=true`, comportamento di successo silenzioso o avviso (come `mkdir -p`);
  - con `parents=false`, errore "File exists".

`response` è allineata ai messaggi POSIX.

## Comando `tree`

### Scopo del comando `tree`

Visualizzare l’intero sotto‑albero a partire da un path, in forma ad albero ASCII, come il comando `tree`.[^4][^1]

### Input del comando `tree`

- `path`: path assoluta della directory radice.
- Opzionale: profondità massima, limite di nodi.

### Comportamento del comando `tree`

- Il server costruisce una rappresentazione ad albero e la serializza in `response` come blocco di testo (es. con indentazione e caratteri ASCII simili a `tree`).
- Se il risultato è troncato per limiti di profondità/nodi, aggiunge una nota alla fine (es. "[tree output truncated]").

## Comando `edit_file`

### Scopo del comando `edit_file`

Modificare il contenuto testuale di un file in modo mirato, evitando sostituzioni implicite dell’intero contenuto.

### Modalità supportate

Almeno due modalità esplicite:

- `mode = "replace_range"` (find & replace esplicito su testo esistente).
- `mode = "append"` (aggiunta in coda).

### Input comune

- `path`: path assoluta del file.
- `mode`: una delle modalità supportate.

### Modalità `replace_range`

Input specifico:

- `old_text_value`: stringa ESATTA da ricercare nel contenuto corrente del file (può essere una riga, un blocco multilinea, ecc.).
- `new_text_value`: stringa nuova che deve sostituire `old_text_value`.

Non esistono opzioni `replace_first`/`replace_all`: il comportamento è fisso e pensato per evitare ambiguità.

Comportamento:

1. Il server legge il contenuto testuale corrente dal DB.
2. Cerca tutte le occorrenze di `old_text_value` nel testo (con regole di case‑sensitivity fisse e documentate).
3. Se **non trova alcuna occorrenza**:
   - il file NON viene modificato;
   - `response` contiene un messaggio tipo: `edit_file: pattern not found in '/path'`.[^6][^7]
4. Se trova **più di una occorrenza**:
   - il file NON viene modificato (protezione contro modifiche ambigue);
   - `response` contiene un messaggio esplicito, ad esempio: `edit_file: pattern is ambiguous (N matches) in '/path'; no changes applied`.
5. Se trova **esattamente una occorrenza**:
   - solo quella singola occorrenza viene sostituita con `new_text_value`;
   - il resto del contenuto rimane invariato;
   - il file aggiornato viene salvato in DB;
   - `response` può essere, ad esempio: `edit_file: replaced 1 occurrence in '/path'`.

In questo modo `edit_file` agisce come un find & replace sicuro e deterministico: l’LLM è costretto a fornire un `old_text_value` sufficientemente specifico da produrre un solo match.

### Modalità `append`

Input specifico:

- `new_text_value`: testo da aggiungere in coda al file esistente.

Comportamento:

- Il server legge il contenuto corrente dal DB.
- Aggiunge `new_text_value` alla fine, gestendo la newline secondo una regola comune (da documentare).
- Salva il risultato.
- `response` conferma l’avvenuto append in stile shell (es. "Appended N characters to '/path'").

## Comando `get_file_binary`

### Scopo del comando `get_file_binary`

Recuperare il contenuto binario del file.

### Input del comando `get_file_binary`

- `path`: path assoluta del file.

### Comportamento del comando `get_file_binary`

- Il server recupera e streamma il contenuto binario al chiamante.
- Il JSON di risposta è usato per messaggi di stato, mentre i dati binari viaggiano nello stream HTTP.
- Nessun dettaglio del backend di storage viene esposto.

## Comando `write_file`

### Scopo del comando `write_file`

Scrivere un file (creazione o sovrascrittura esplicita) con contenuto testuale e/o binario.

### Input del comando `write_file`

- `path`: path assoluta del file.
- `content_text` (opzionale): contenuto testuale.
- `content_binary` (opzionale): contenuto binario.
- `overwrite` (opzionale): controlla la semantica in caso il file esista già.

### Comportamento del comando `write_file`

- Se il file non esiste:
  - viene creato con i contenuti forniti.
- Se il file esiste:
  - se `overwrite=true`, il contenuto viene sostituito in base ai campi forniti;
  - se `overwrite=false`, viene restituito un errore in `response`.

## Comando `glob`

### Scopo del comando `glob`

Ricercare file per pattern sul path (glob), imitando il comportamento delle shell (es. `**/*.md`).[^4][^1]

### Input del comando `glob`

- `pattern`: pattern su path assoluti (con wildcard tipo `*`, `?`, `**`).

### Comportamento del comando `glob`

- Il server traduce il pattern in query sull’indice dei path e restituisce in `response` una lista di path matching formattata come output di una shell (una riga per path, ad esempio).
- Eventuali limiti di risultati vengono segnalati in fondo alla `response`.

## Comando `grep`

### Scopo del comando `grep`

Cercare un pattern nel contenuto testuale dei file, in un sotto‑albero, emulando `grep`.[^4][^1]

### Input del comando `grep`

- `pattern`: stringa o espressione regolare.
- `path`: directory (assoluta) di partenza.
- Opzioni aggiuntive (facoltative): case sensitivity, estensioni da includere, limiti di risultati.

### Comportamento del comando `grep`

- Il server interroga l’indice testuale in DB per i file sotto `path` che contengono il pattern.
- La `response` contiene un output testuale nel formato classico di `grep`, ad esempio:
  - `"/path/file.txt:42: matched line text"` per ogni occorrenza.
- Vengono rispettati i limiti di quantità per non saturare il modello; se troncato, la `response` lo indica.

## Comando `get_file_metadata`

### Scopo del comando `get_file_metadata`

Recuperare informazioni di metadato su file e directory.

### Input del comando `get_file_metadata`

- `path`: path assoluta di file o directory.

### Comportamento del comando `get_file_metadata`

- Il server fornisce, in `response`, una rappresentazione testuale dei metadati simile a quella ottenibile con comandi come `stat` o `ls -l` (es. dimensione, permessi logici, date, tipo, estensione).[^3]
- Facoltativamente possono essere inclusi campi JSON strutturati aggiuntivi, ma `response` resta il riferimento principale per l’agente.

## Comportamento trasversale

### Coerenza con POSIX

Per tutti i comandi, la stringa in `response` deve essere il più possibile simile a quella di un comando POSIX equivalente (output normale o messaggi d’errore), in modo che l’LLM possa ragionare come se stesse interagendo con una shell reale.[^8][^1]

### Nessun ID esposto

- Le API accettano e restituiscono sempre path assolute.
- Gli ID interni (chiavi primarie, identificatori di storage, ecc.) sono completamente nascosti.

### Astrazione di storage

- Nessun comando espone bucket, key, endpoint o altri dettagli del backend object storage.
- Tutte le operazioni sullo storage avvengono esclusivamente all’interno del proxy.

Queste specifiche aggiornate riflettono i requisiti di compatibilità POSIX, sicurezza e usabilità per agenti LLM e servizi interni, con una semantica di `edit_file` basata su `old_text_value`/`new_text_value` che applica la sostituzione solo se esiste un singolo match univoco.

---

## References

[^1]: [Chapter 4 Linux Basic Commands | DOCX - Slideshare](https://www.slideshare.net/slideshow/chapter-3-linux-basic-commands/75021506) - This document provides summaries of common Linux commands, including ls, mkdir, cd, rmdir, rm, cp, m...

[^2]: [Basic Unix Commands — Practical Computing for Biologists](https://people.duke.edu/~ccc14/pcfb/unix.html) - rmdir - remove directory; ls - list directory; cp - copy files; mv - move files; rm - remove files. ...

[^3]: [Basic commands and utilities – Developers ultimate guide: Linux ...](https://pressbooks.senecapolytechnic.ca/uli101/chapter/week-2-unix-file-system-and-common-utilities/) - Basic commands and utilities ; touch, Creates a new empty file or updates the timestamp of an existi...

[^4]: [Linux Basic Commands: grep ls cd cat cp rm scp | Coffee bytes](https://coffeebytes.dev/en/linux/linux-basic-commands-grep-ls-cd-cat-cp-rm-scp/) - Usage and common options of the linux terminal commands: grep, ls, cd, clear, history, cat, tail, he...

[^5]: [Basic Linux Commands to Know: A Beginner's Guide](https://dev.to/bennyfmo_237/basic-linux-commands-to-know-a-beginners-guide-41mf) - 1. pwd (Print Working Directory) · 2. ls (List Directory Contents) · 3. cd (Change Directory) · 4. m...

[^6]: [How to Use sed to Find and Replace Strings in Files - Linuxize](https://linuxize.com/post/how-to-use-sed-to-find-and-replace-string-in-files/) - How do I replace text only on lines that match a pattern? Use a regex address before the substitute ...

[^7]: [Finding and Replacing Text in Vim - Anthony Sciamanna](https://anthonysciamanna.com/2015/09/27/finding-and-replacing-text-in-vim.html) - The substitute command allows you to execute any find and replace action across a file (or section o...

[^8]: [List of POSIX commands - Wikipedia](https://en.wikipedia.org/wiki/List_of_POSIX_commands)
