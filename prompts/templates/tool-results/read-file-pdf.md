---
note: "read_file on a PDF: PDFs are not read natively. Rendered as ONE line: line breaks here are joined with spaces."
---
This is a PDF document.
PDFs are not read natively.
Extract it first via `exec`: either extract text (e.g. `pdftotext`) or render pages to images (e.g. `pdftoppm` / `pdftocairo` / ImageMagick) and inspect them with `read_file`.
If no such tool is available on this host, say so instead of guessing the contents.
