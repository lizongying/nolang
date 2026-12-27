---
sidebar_position: 3
---

# Standardbibliothek

Die Nolang-Standardbibliothek (`src/std/`) enthält über 80 Module und deckt Formatierung, Mathematik, Zeichenketten, Datenstrukturen, Kodierung/Dekodierung, Kryptografie, Kompression, Dateioperationen, I/O-Abstraktionen, asynchrone Coroutinen, Dateityp-Erkennung und mehr ab.

Verwendung: `# std/xxx` (Kernmodule benötigen keinen Import).

> **Die alte Syntax `use std/xxx` funktioniert weiterhin, ist aber veraltet (deprecated); die neue Syntax `# std/xxx` wird empfohlen.**

> **Hinweis: Alle Codebeispiele in diesem Dokument folgen der Regel „eine Anweisung pro Zeile" — es ist verboten, mit Semikolon `;` oder Komma `,` mehrere Anweisungen in eine Zeile zu schreiben.** Zum Beispiel ist `out = from-i64(v), out = from-u64(v)` falsch und muss auf mehrere Zeilen aufgeteilt werden.

> **Zuerst wiederverwenden, das Rad nicht neu erfinden.** Wenn Sie eine Funktion benötigen, prüfen Sie zuerst die Standardbibliothek (die auf dieser Seite aufgeführten Module; Kernmodule benötigen keinen Import). Falls sie fehlt, suchen Sie mit `no search <Stichwort>` in den nohub-Community-Paketen, nutzen Sie `no info <Paket>` für Installations-/Importbefehle und `no docs <Paket>` für die Dokumentation; binden Sie ein passendes Paket mit `no add <tool>[:<version>]@<host>/<owner>/<repo>` ein (für Binärwerkzeuge `no install`). Schreiben Sie es nur selbst, wenn weder Bibliothek noch Paket den Bedarf deckt.

---

## Modulkategorien

- [Grundtypen](basic-types)
- [Kernbibliothek](core-library)
- [Betriebssystem und Dateien](os-and-files)
- [Zeit und Datum](time-and-date)
- [Protokollierung](logging)
- [Datenstrukturen](data-structures)
- [Datenbank](database)
- [Kodierung](encoding)
- [Archive](archives)
- [Kryptografie und Hashing](crypto)
- [Datenaustausch](data-exchange)
- [Thread-Synchronisation](sync)
- [Atomare Operationen](atomic)
- [Sonstiges](others)
- [Modulübersicht](module-overview)
