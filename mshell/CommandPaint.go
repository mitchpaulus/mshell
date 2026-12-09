package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

type commandViewport struct {
	Start RowIndex
	Rows int
	CursorRow RowIndex
	CursorCol Cells
	HidePrompt bool
	ReserveScratch bool
}

// Move the window only when the cursor leaves it, or shrinking the command
// removes its last rows. Logical wrapping is independent of viewport movement.
// A tall command reserves one scratch row when the screen has at least two.
func commandViewportFor(layout LayoutResult, region ProbeRegion) commandViewport {
	cursorRow, cursorCol := layout.CursorRow, layout.CursorCol
	if cursorCol == region.Columns { cursorRow++; cursorCol = 0 }
	totalRows := max(len(layout.Rows), int(cursorRow)+1)
	capacity := max(1, region.ScreenRows-1)
	rows := min(totalRows, capacity)
	start := min(max(0, region.ViewportStart), RowIndex(totalRows-rows))
	if cursorRow < start { start = cursorRow }
	if cursorRow >= start+RowIndex(rows) { start = cursorRow-RowIndex(rows)+1 }
	return commandViewport{
		Start: start,
		Rows: rows,
		CursorRow: cursorRow-start,
		CursorCol: cursorCol,
		HidePrompt: region.PromptHidden || totalRows > capacity,
		ReserveScratch: totalRows > capacity && region.ScreenRows > 1,
	}
}

// Painting may occupy the whole screen. Probing additionally requires room
// for a scratch row, which ProbeRegion.validate checks separately.
func (region *ProbeRegion) validatePaintRegion() error {
	if region.Columns < 4 || region.Columns > Cells(maxTerminalCoordinate) || region.ScreenRows < 1 || region.ScreenRows > int(maxTerminalCoordinate) {
		return fmt.Errorf("command paint: unsupported terminal geometry")
	}
	if (region.OriginRow < 1 && !(region.RelativeOrigin && region.OriginRow == 0)) || int(region.OriginRow) > region.ScreenRows || region.OriginCol < 1 || Cells(region.OriginCol) > region.Columns {
		return fmt.Errorf("command paint: invalid region origin")
	}
	if region.RelativeOrigin && region.OriginRow != 0 { return fmt.Errorf("command paint: relative origin has an absolute row") }
	if region.PaintedRows < 1 || region.PaintedRows > region.ScreenRows || region.CursorRow < 0 || int(region.CursorRow) >= region.PaintedRows || region.ViewportStart < 0 || region.TrailerRows < 0 {
		return fmt.Errorf("command paint: invalid previous frame")
	}
	if region.TrailerRows > 0 && !region.ScratchOwned {
		return fmt.Errorf("command paint: trailer rows must own scratch")
	}
	if region.PromptHidden && (region.OriginCol != 1 || region.CommandStartCol < 0 || region.CommandStartCol >= region.Columns) {
		return fmt.Errorf("command paint: invalid hidden prompt geometry")
	}
	if region.ownedRows() > region.ScreenRows || int(region.OriginRow)+region.ownedRows()-1 > region.ScreenRows {
		return fmt.Errorf("command paint: owned region extends beyond terminal")
	}
	return nil
}

// appendCommandPaint assembles a full repaint without terminal I/O. The region
// describes the previous physical cursor and owned rows, not the new layout.
// Reserve additional rows before painting so natural wraps cannot scroll away
// the origin. The prompt prefix is preserved until a tall command takes over
// the screen. After that, every cell in the first physical row is owned.
func (state *TermState) appendCommandPaint(dst []byte, region ProbeRegion) ([]byte, ProbeRegion, error) {
	if err := region.validatePaintRegion(); err != nil { return dst, region, err }
	layout := state.displayLayout
	if len(layout.Rows) == 0 || state.queuedInputIndex < len(state.queuedInput) || !state.displayFrameCurrent() || state.displayCursor != state.index {
		return dst, region, fmt.Errorf("command paint: no current prepared frame")
	}
	if state.displayColumns != region.Columns || state.displayStartCol != region.commandStartCol() {
		return dst, region, fmt.Errorf("command paint: geometry changed since preparation")
	}
	if layout.CursorRow < 0 || int(layout.CursorRow) >= len(layout.Rows) || layout.CursorCol < 0 || layout.CursorCol > region.Columns {
		return dst, region, fmt.Errorf("command paint: invalid layout cursor")
	}

	view := commandViewportFor(layout, region)

	// Completion rows fill whatever the command leaves, one row per line, and
	// never appear once a tall command owns the screen.
	trailerLines, trailerHighlights := state.completionTrailerLines(region.ScreenRows-view.Rows, view.HidePrompt, region.Columns)
	trailers := len(trailerLines)

	previousOwned := region.ownedRows()
	wantedRows := view.Rows + trailers
	if view.ReserveScratch && trailers == 0 { wantedRows++ }
	ownedRows := max(previousOwned, wantedRows)
	next := region
	if !region.RelativeOrigin {
		next.OriginRow -= OneBasedTerminalCoord(max(0, int(region.OriginRow)+ownedRows-1-region.ScreenRows))
	}
	next.CursorRow = view.CursorRow
	next.PaintedRows = view.Rows
	next.TrailerRows = trailers
	next.ViewportStart = view.Start
	if view.HidePrompt {
		next.CommandStartCol = region.commandStartCol()
		next.PromptHidden = true
		next.OriginCol = 1
	}
	// A cleared leftover row can be reused as scratch immediately below the
	// new contents. Any further cleared rows are relinquished.
	next.ScratchOwned = trailers > 0 || ownedRows > view.Rows

	dst = append(dst, "\033[0m\r"...)
	if region.CursorRow > 0 { dst = appendProbeCursorControl(dst, int(region.CursorRow), 'A') }
	dst = appendProbeCursorControl(dst, int(next.OriginCol), 'G')
	if ownedRows > previousOwned {
		if previousOwned > 1 { dst = appendProbeCursorControl(dst, previousOwned-1, 'B') }
		for i := previousOwned; i < ownedRows; i++ { dst = append(dst, '\r', '\n') }
		if ownedRows > 1 { dst = appendProbeCursorControl(dst, ownedRows-1, 'A') }
		dst = appendProbeCursorControl(dst, int(next.OriginCol), 'G')
	}

	// Clear only owned cells, including old scratch and rows left by a longer
	// command. Clearing before paint preserves the pending wrap between rows
	// joined by one-cell natural autowrap.
	dst = append(dst, "\033[K"...)
	for i := 1; i < ownedRows; i++ { dst = append(dst, "\r\033[1B\033[2K"...) }
	if ownedRows > 1 {
		dst = appendProbeCursorControl(dst, ownedRows-1, 'A')
		dst = appendProbeCursorControl(dst, int(next.OriginCol), 'G')
	}

	if view.Start == 0 && next.PromptHidden {
		dst = appendProbeCursorControl(dst, int(next.CommandStartCol)+1, 'G')
	}
	visibleEnd := min(len(layout.Rows), int(view.Start)+view.Rows)
	// Printable-ASCII rows tile the source, so byte offsets accumulate; rows
	// above the viewport still advance the offset without painting.
	styles := stylePainter{spans: state.displayStyles}
	var offset ByteOffset
	for i := 0; i < int(view.Start) && len(state.displayAtoms) == 0; i++ { offset += ByteOffset(len(layout.Rows[i].Text)) }
	for i := int(view.Start); i < visibleEnd; i++ {
		row := layout.Rows[i]
		if i > int(view.Start) {
			switch layout.Rows[i-1].EndType {
			case RowEndSoftExact: // The next one-cell atom triggers autowrap.
			case RowEndHard, RowEndForcedHardWrap:
				dst = append(dst, '\r', '\n')
			default:
				return dst, region, fmt.Errorf("command paint: unsupported row transition")
			}
		}
		if len(state.displayAtoms) == 0 {
			dst = styles.appendText(dst, offset, row.Text)
			offset += ByteOffset(len(row.Text))
		} else {
			for j := row.AtomStart; j < row.AtomEnd; j++ {
				atom := state.displayAtoms[j]
				dst = styles.appendText(dst, atom.SourceStart, atom.displayText(state.displaySource))
			}
		}
	}
	// A full final row can put the cursor in a blank logical row after the
	// command. It may be the entire viewport on a one-row terminal.
	paintedLayoutRows := visibleEnd-int(view.Start)
	if view.Rows > paintedLayoutRows && paintedLayoutRows > 0 { dst = append(dst, '\r', '\n') }
	// The right prompt's line for the command's row shares the row of a
	// one-row command, with at least one blank cell between them. The cursor is then on its row and before it, so
	// a terminal that wraps the row again after a resize adds no rows above
	// the cursor.
	if width := state.rightPromptWidth; width > 0 && !next.PromptHidden && view.Rows == 1 && len(layout.Rows) == 1 &&
		region.commandStartCol()+layout.Rows[0].Width+1+width <= region.Columns {
		dst = append(dst, "\033[0m"...)
		dst = appendProbeCursorControl(dst, int(region.Columns-width)+1, 'G')
		dst = append(dst, state.rightPromptPaint...)
	}
	// Each trailer row is truncated to atoms that fit one row, so painting it
	// can never wrap. CRLF first cancels any pending wrap from the row above.
	for i, line := range trailerLines {
		dst = append(dst, "\033[0m\r\n"...)
		dst = state.appendTrailerRow(dst, SourceText(line), trailerHighlights[i], region.Columns)
	}
	// CR cancels pending wrap without advancing a row. Cursor movement cannot
	// accidentally trigger a second wrap after an exact fill or forced CRLF.
	dst = append(dst, "\033[0m\r"...)
	if distance := view.Rows+trailers-1-int(view.CursorRow); distance > 0 { dst = appendProbeCursorControl(dst, distance, 'A') }
	dst = appendProbeCursorControl(dst, int(view.CursorCol)+1, 'G')
	return dst, next, nil
}

// On a write error the physical cursor is untrusted: the caller must leave the
// editor through terminal cleanup. Never publish bookkeeping for a partial
// write. A successful repaint is one write from the reusable render buffer.
func (state *TermState) paintCommandDisplay(writer io.Writer, region *ProbeRegion) error {
	output, next, err := state.appendCommandPaint(state.renderBuffer[:0], *region)
	state.renderBuffer = output
	if err != nil { return err }
	if err = writeProbeOutput(writer, output); err != nil { return err }
	*region = next
	return nil
}

// Command-only replacement-renderer entry point. The caller owns anchoring,
// terminal modes and resize serialization. Suggestions and completions must
// join this region before replacing the legacy interactive renderer.
func (state *TermState) refreshCommandDisplay(writer io.Writer, readTerminal func() (TerminalToken, error), region *ProbeRegion) (bool, error) {
	if region.Columns < 4 {
		return state.prepareCommandDisplay(region.commandStartCol(), region.Columns, nil)
	}
	if err := region.validatePaintRegion(); err != nil { return false, err }
	var ready bool
	var err error
	if region.PaintedRows < region.ScreenRows {
		ready, err = state.prepareMeasuredCommandDisplay(writer, readTerminal, region)
	} else {
		// A full-screen frame has no scratch row. Keep cached measurements and
		// placeholders until editing frees room; this is not a failed batch.
		ready, err = state.prepareCommandDisplay(region.commandStartCol(), region.Columns, nil)
	}
	if !ready || err != nil { return false, err }
	if err = state.paintCommandDisplay(writer, region); err != nil { return false, err }
	return true, nil
}

// prepareCommandDisplay completes one serialized editor frame. measure, when
// supplied, must finish/drain its transaction and queue input without applying
// edits. The caller applies queued tokens through the normal editor loop and
// prepares again before painting. No layout from an obsolete frame is exposed.
// A nil measure uses cached widths and placeholders without terminal I/O.
func (state *TermState) prepareCommandDisplay(startCol, columns Cells, measure func([]string) error) (bool, error) {
	clear(state.displayLayout.Rows)
	state.displayLayout = LayoutResult{Rows: state.displayLayout.Rows[:0]}
	state.displayAtoms = state.displayAtoms[:0]
	clear(state.widthMisses)
	state.widthMisses = state.widthMisses[:0]
	state.displaySource = state.currentCommand
	state.displaySuggestion = 0
	if suffix := state.suggestionSuffix(); len(suffix) > 0 {
		state.displaySource = SourceText(state.lineArena.concat(string(state.currentCommand), string(suffix), ""))
		state.displaySuggestion = len(suffix)
	}
	state.displayStyles = state.commandStyleSpansInto(state.displayStyles[:0], state.currentCommand)
	if state.displaySuggestion > 0 {
		state.displayStyles = append(state.displayStyles, styleSpan{Start: ByteOffset(len(state.currentCommand)), End: ByteOffset(len(state.displaySource)), SGR: "\033[90m"})
	}
	state.displayCursor = state.index
	state.displayStartCol = startCol
	state.displayColumns = columns

	if state.queuedInputIndex < len(state.queuedInput) || columns < 4 || columns > Cells(maxTerminalCoordinate) || startCol < 0 || startCol >= columns {
		return false, nil
	}

	if isAllPrintableAscii(state.displaySource) {
		state.widthMisses = state.appendCompletionMisses(state.widthMisses, columns)
		if measure != nil && !state.widthProbesBlocked && len(state.widthMisses) > 0 {
			if err := measure(state.widthMisses); err != nil {
				return false, err
			}
			if state.queuedInputIndex < len(state.queuedInput) {
				return false, nil
			}
		}
		state.displayLayout = layoutPrintableAsciiInto(state.displayLayout.Rows, state.displaySource, state.index, startCol, columns)
		return true, nil
	}

	state.displayAtoms = segmentAtomsInto(state.displayAtoms, state.displaySource)
	state.widthMisses = resolveCachedWidths(state.widthMisses, state.displaySource, state.displayAtoms, &state.widthCache, &state.eligibilityCache, columns)
	state.widthMisses = state.appendCompletionMisses(state.widthMisses, columns)
	if measure != nil && !state.widthProbesBlocked && len(state.widthMisses) > 0 {
		if err := measure(state.widthMisses); err != nil {
			return false, err
		}
		// A valid batch still populates the session cache when keys arrived in
		// flight. Defer layout until those keys have been applied, including
		// submission and its prompt query, after all reports have drained.
		if state.queuedInputIndex < len(state.queuedInput) {
			return false, nil
		}
	}
	finishWidthResolution(state.displaySource, state.displayAtoms, &state.widthCache)
	state.displayLayout = layoutAtomsInto(state.displayLayout.Rows, state.displayAtoms, state.index, startCol, columns)
	return true, nil
}

// The replacement painter supplies its previously painted, anchored region.
// Keep this entry point separate from the legacy painter, which cannot yet
// guarantee scratch ownership. The batch storage belongs to the editor session.
func (state *TermState) prepareMeasuredCommandDisplay(writer io.Writer, readTerminal func() (TerminalToken, error), region *ProbeRegion) (bool, error) {
	return state.prepareCommandDisplay(region.commandStartCol(), region.Columns, func(candidates []string) error {
		return state.measureWidths(writer, readTerminal, region, &state.widthBatch, candidates)
	})
}

// appendRightPromptLine appends one line of the right prompt, atoms[from:to],
// as it is written from the cursor, and the sequence that turns its styles
// off. The styles set on the lines before it are written first, so a color
// carries over a line break as it does in the prompt.
func appendRightPromptLine(dst []byte, right promptRender, atoms []DisplayAtom, from, to int) []byte {
	checkPromptStyles(right.Styles, len(right.Text))
	end := ByteOffset(len(right.Text))
	if to < len(atoms) { end = atoms[to].SourceStart }
	next := 0
	for _, atom := range atoms[from:to] {
		for ; next < len(right.Styles) && right.Styles[next].Offset <= atom.SourceStart; next++ { dst = append(dst, right.Styles[next].Seq...) }
		dst = append(dst, atom.displayText(right.Text)...)
	}
	// A hyperlink is ended by the style after its text.
	for ; next < len(right.Styles) && right.Styles[next].Offset <= end; next++ { dst = append(dst, right.Styles[next].Seq...) }
	return append(dst, "\033[0m"...)
}

// rightPromptLineWidth is the cells one line of the right prompt takes. Like
// a command's row, the line keeps each atom RequiredCells from the edge, so
// the width includes the blank cells that takes.
func rightPromptLineWidth(atoms []DisplayAtom) Cells {
	var width, blank Cells
	for i := len(atoms)-1; i >= 0; i-- {
		blank = max(blank, atoms[i].RequiredCells-atoms[i].Width-width)
		width += atoms[i].Width
	}
	return width+blank
}

// rightPromptRow is a line of the right prompt painted on a prompt row above
// the command's row. rowsToPromptTop needs it after a size change.
type rightPromptRow struct {
	promptLineEnd ByteOffset // Where the prompt's line on this row ends in promptText.
	gap           Cells      // Blank cells between the prompt's line and the right prompt's.
	start, end    ByteOffset // The right prompt's line in rightPrompt.Text.
}

// paintPrompt lays out the known prompt text with the same atoms, measured
// widths, placeholders and wrap rules as command text. The caller is in raw
// mode. Starting at column one and ending at the layout's cursor establishes
// the command origin without asking the terminal for its position.
func (state *TermState) paintPrompt(writer io.Writer, readTerminal func() (TerminalToken, error), source SourceText) error {
	columns := Cells(state.numCols)
	if columns < 4 || columns > Cells(maxTerminalCoordinate) || state.numRows < 1 || state.numRows > int(maxTerminalCoordinate) {
		return fmt.Errorf("prompt: unsupported terminal geometry")
	}
	// The prompt is painted for every line, into memory kept from the last one.
	state.renderBuffer = append(state.renderBuffer[:0], "\r\033[0m"...)
	if err := writeProbeOutput(writer, state.renderBuffer); err != nil { return err }
	state.promptText = source
	region := ProbeRegion{RelativeOrigin: true, OriginCol: 1, PaintedRows: 1, ScreenRows: state.numRows, Columns: columns}
	state.promptAtoms = segmentAtomsInto(state.promptAtoms, source)
	atoms := state.promptAtoms
	misses := resolveCachedWidths(nil, source, atoms, &state.widthCache, &state.eligibilityCache, columns)
	// The right prompt's unknown widths are measured with the prompt's.
	right := state.rightPrompt.Text
	state.rightPromptAtoms = segmentAtomsInto(state.rightPromptAtoms, right)
	for _, miss := range resolveCachedWidths(nil, right, state.rightPromptAtoms, &state.widthCache, &state.eligibilityCache, columns) {
		if len(misses) < maxWidthProbes && !slices.Contains(misses, miss) { misses = append(misses, miss) }
	}
	if len(misses) > 0 && state.numRows > 1 {
		if err := state.measureWidths(writer, readTerminal, &region, &state.widthBatch, misses); err != nil { return err }
	}
	finishWidthResolution(source, atoms, &state.widthCache)
	finishWidthResolution(right, state.rightPromptAtoms, &state.widthCache)
	layout := layoutAtomsInto(state.promptRows, atoms, ByteOffset(len(source)), 0, columns)
	state.promptRows = layout.Rows
	// Each style is written before the first atom at or after its offset.
	// A background color is turned off for each line break and set again
	// after it; otherwise a terminal that scrolls fills the new row with it.
	output := state.renderBuffer[:0]
	styles := state.promptStyles
	checkPromptStyles(styles, len(source))
	next, bg := 0, ""
	writeStyles := func(upTo ByteOffset) {
		for ; next < len(styles) && styles[next].Offset <= upTo; next++ {
			output = append(output, styles[next].Seq...)
			switch styles[next].Bg {
			case bgSet:
				bg = styles[next].Seq
			case bgClear:
				bg = ""
			}
		}
	}
	lineBreak := func() {
		if bg != "" {
			output = append(output, "\033[49m"...)
		}
		output = append(output, '\r', '\n')
		output = append(output, bg...)
	}
	for i, row := range layout.Rows {
		if i > 0 && layout.Rows[i-1].EndType != RowEndSoftExact {
			lineBreak()
		}
		for j := row.AtomStart; j < row.AtomEnd; j++ {
			writeStyles(atoms[j].SourceStart)
			output = append(output, atoms[j].displayText(source)...)
		}
	}
	writeStyles(ByteOffset(len(source)))
	row, col := int(layout.CursorRow), int(layout.CursorCol)
	if layout.PendingWrap {
		lineBreak()
		row++
		col = 0
	}
	output = append(output, "\033[0m"...)
	// The right prompt's lines go with the prompt's lines, counted from the
	// top. The line beside the prompt's last line shares the command's row,
	// and is painted with the command. A line beside an earlier prompt line is
	// painted here, when that prompt line is one row and leaves a blank cell
	// before it. Lines after the prompt's last line are not shown.
	state.rightPromptWidth = 0
	state.rightPromptPaint = state.rightPromptPaint[:0]
	state.rightPromptRows = state.rightPromptRows[:0]
	rightAtoms := state.rightPromptAtoms
	movedUp := false
	for lineStart, promptRow := 0, 0; lineStart < len(rightAtoms) && promptRow < len(layout.Rows); promptRow++ {
		lineEnd := lineStart
		for lineEnd < len(rightAtoms) && rightAtoms[lineEnd].Kind != AtomHardBreak { lineEnd++ }
		// The prompt's line starts at promptRow. Find the row it ends on.
		lastRow := promptRow
		for layout.Rows[lastRow].EndType != RowEndHard && layout.Rows[lastRow].EndType != RowEndFinal { lastRow++ }
		width := rightPromptLineWidth(rightAtoms[lineStart:lineEnd])
		if layout.Rows[lastRow].EndType == RowEndFinal {
			if width > 0 {
				state.rightPromptWidth = width
				// This line is painted again for each key, so its bytes are built once here.
				state.rightPromptPaint = appendRightPromptLine(state.rightPromptPaint, state.rightPrompt, rightAtoms, lineStart, lineEnd)
			}
			break
		}
		// A row that scrolled off the top of the screen cannot be reached.
		up := row-promptRow
		if gap := columns-layout.Rows[promptRow].Width-width; width > 0 && lastRow == promptRow && gap >= 1 && up < state.numRows {
			output = appendProbeCursorControl(output, up, 'A')
			output = appendProbeCursorControl(output, int(columns-width)+1, 'G')
			output = appendRightPromptLine(output, state.rightPrompt, rightAtoms, lineStart, lineEnd)
			// CR cancels the pending wrap of a line that ends in the last column.
			output = append(output, '\r')
			output = appendProbeCursorControl(output, up, 'B')
			movedUp = true
			lineEndOffset := ByteOffset(len(right))
			if lineEnd < len(rightAtoms) { lineEndOffset = rightAtoms[lineEnd].SourceStart }
			state.rightPromptRows = append(state.rightPromptRows, rightPromptRow{
				promptLineEnd: atoms[layout.Rows[promptRow].AtomEnd].SourceStart, gap: gap,
				start: rightAtoms[lineStart].SourceStart, end: lineEndOffset,
			})
		}
		lineStart, promptRow = lineEnd+1, lastRow
	}
	if movedUp { output = appendProbeCursorControl(output, col+1, 'G') }
	state.renderBuffer = output
	if err := writeProbeOutput(writer, output); err != nil { return err }
	state.numPromptLines = row+1
	origin := 0
	if !region.RelativeOrigin { origin = min(state.numRows, int(region.OriginRow)+row) }
	state.anchorCommandRegion(origin, col+1)
	state.commandRegion.RelativeOrigin = region.RelativeOrigin
	state.promptRow = origin
	return nil
}

// resizeCommandRegion keeps a command that has taken over the whole screen
// where it is after a size change; the prompt is already gone, so there is
// nothing to redraw above it. Rows above may have scrolled, so the absolute
// origin is dropped; painting only needs relative rows. A frame taller than
// the new screen is clamped to what still fits.
func (state *TermState) resizeCommandRegion(columns Cells, rows int) {
	region := &state.commandRegion
	region.Columns, region.ScreenRows = columns, rows
	region.OriginRow, region.RelativeOrigin = 0, true
	region.PaintedRows = max(1, min(region.PaintedRows, rows))
	region.CursorRow = min(region.CursorRow, RowIndex(region.PaintedRows-1))
	region.TrailerRows = min(region.TrailerRows, rows-region.PaintedRows)
	region.ScratchOwned = region.TrailerRows > 0
}

// rowsToPromptTop counts the rows between the cursor and the prompt's first
// row after a size change. Terminals differ in what they do to rows that
// autowrapped before the resize. Most rejoin them and wrap again at the new
// width, so laying out the prompt and the painted command up to the cursor at
// the new width gives the count. xterm keeps the old rows, so the count is
// the one already painted. MSHREFLOW=0 selects the second model.
func (state *TermState) rowsToPromptTop(columns Cells) int {
	if !state.resizeReflow {
		return state.numPromptLines - 1 + int(state.commandRegion.CursorRow)
	}
	painted := state.displaySource[:min(int(state.displayCursor), len(state.displaySource))]
	source := state.promptText + painted
	if len(state.rightPromptRows) > 0 {
		// A row with a line of the right prompt on it is as long as the old
		// width, so the terminal wraps it when the new width is less. Lay out
		// what is on that row: the prompt's line, the blank cells and the
		// right prompt's line.
		var onScreen strings.Builder
		from := ByteOffset(0)
		for _, r := range state.rightPromptRows {
			onScreen.WriteString(string(state.promptText[from:r.promptLineEnd]))
			for range r.gap { onScreen.WriteByte(' ') }
			onScreen.WriteString(string(state.rightPrompt.Text[r.start:r.end]))
			from = r.promptLineEnd
		}
		onScreen.WriteString(string(state.promptText[from:]))
		onScreen.WriteString(string(painted))
		source = SourceText(onScreen.String())
	}
	atoms := segmentAtomsInto(nil, source)
	resolveCachedWidths(nil, source, atoms, &state.widthCache, &state.eligibilityCache, columns)
	finishWidthResolution(source, atoms, &state.widthCache)
	return int(layoutAtomsInto(nil, atoms, ByteOffset(len(source)), 0, columns).CursorRow)
}

// redrawPromptAfterResize moves to the prompt's first row, clears everything
// from there down, and paints the same prompt again at the new width. The
// command is repainted by the frame that follows. No new prompt is ever
// printed for a resize.
func (state *TermState) redrawPromptAfterResize(writer io.Writer, readTerminal func() (TerminalToken, error), columns Cells, rows int) error {
	state.numCols, state.numRows = int(columns), rows
	if state.commandRegion.PromptHidden {
		state.resizeCommandRegion(columns, rows)
		return nil
	}
	output := []byte("\033[0m\r")
	if up := state.rowsToPromptTop(columns); up > 0 { output = appendProbeCursorControl(output, up, 'A') }
	output = append(output, "\033[J"...)
	if err := writeProbeOutput(writer, output); err != nil { return err }
	return state.paintPrompt(writer, readTerminal, state.promptText)
}

// anchorCommandRegion starts a fresh editing region at the reported prompt
// cursor. The first frame owns exactly the prompt row; nothing is painted yet.
func (state *TermState) anchorCommandRegion(row int, col int) {
	state.commandRegion = ProbeRegion{
		OriginRow: OneBasedTerminalCoord(row),
		OriginCol: OneBasedTerminalCoord(col),
		PaintedRows: 1,
		ScreenRows: state.numRows,
		Columns: Cells(state.numCols),
	}
}

// updateHistoryCompletion refreshes the ghost suggestion for the current
// command and returns how many suffix bytes it adds, negative when none.
func (s *TermState) updateHistoryCompletion() int {
	s.historyComplete = SourceText(SearchHistory(string(s.currentCommand), historyToSave))
	numToAdd := len(s.historyComplete) - len(s.currentCommand)
	if numToAdd < 0 {
		s.historyComplete = SourceText(SearchHistory(string(s.currentCommand), s.previousHistory))
		numToAdd = len(s.historyComplete) - len(s.currentCommand)
	}
	return numToAdd
}

// refreshInteractiveDisplay paints the editor after a token is handled. It
// measures widths through the anchored region and leaves a frame unpainted
// only while keys queued during measurement still wait for the editor loop.
func (state *TermState) refreshInteractiveDisplay(renderHistory bool) error {
	state.showSuggestion = renderHistory
	if renderHistory {
		state.updateHistoryCompletion()
	}

	read := func() (TerminalToken, error) { return state.InteractiveLexer(state.stdInState) }
	previousCols, previousRows := state.numCols, state.numRows
	state.UpdateSize()
	if Cells(state.numCols) != state.commandRegion.Columns || state.numRows != state.commandRegion.ScreenRows {
		state.Logf("Terminal resized %dx%d -> %dx%d; redrawing prompt in place\n", previousCols, previousRows, state.numCols, state.numRows)
		if err := state.redrawPromptAfterResize(os.Stdout, read, Cells(state.numCols), state.numRows); err != nil { return err }
	}

	var ready bool
	var err error
	if renderHistory {
		ready, err = state.refreshCommandDisplay(os.Stdout, read, &state.commandRegion)
	} else {
		// Submission paints from cached widths only; no measurement can queue
		// keys past the command that is about to run.
		ready, err = state.prepareCommandDisplay(state.commandRegion.commandStartCol(), state.commandRegion.Columns, nil)
		if ready && err == nil { err = state.paintCommandDisplay(os.Stdout, &state.commandRegion) }
	}
	if err != nil { return err }
	if !ready && state.queuedInputIndex >= len(state.queuedInput) {
		state.Logf("Region renderer skipped frame: %dx%d\n", state.numCols, state.numRows)
	}
	return nil
}

// A style span covers source bytes [Start, End) with one SGR sequence. Spans
// are sorted, non-overlapping, and never enter layout or width arithmetic.
type styleSpan struct {
	Start ByteOffset
	End   ByteOffset
	SGR   string
}

// stylePainter walks spans in source order while painting. It resets before
// switching styles so each span stands alone; the painter resets again at end.
type stylePainter struct {
	spans   []styleSpan
	next    int
	current string
}

func (p *stylePainter) styleAt(offset ByteOffset) string {
	for p.next < len(p.spans) && p.spans[p.next].End <= offset { p.next++ }
	if p.next < len(p.spans) && p.spans[p.next].Start <= offset { return p.spans[p.next].SGR }
	return ""
}

func (p *stylePainter) switchTo(dst []byte, sgr string) []byte {
	if sgr == p.current { return dst }
	if p.current != "" { dst = append(dst, "\033[0m"...) }
	dst = append(dst, sgr...)
	p.current = sgr
	return dst
}

// appendText paints text whose first byte sits at offset in the display
// source. Atoms take the style at their first byte; ASCII rows may split.
func (p *stylePainter) appendText(dst []byte, offset ByteOffset, text string) []byte {
	for len(text) > 0 {
		sgr := p.styleAt(offset)
		end := len(text)
		if p.next < len(p.spans) {
			if sgr == "" {
				end = min(end, int(p.spans[p.next].Start-offset))
			} else {
				end = min(end, int(p.spans[p.next].End-offset))
			}
		}
		if end <= 0 { end = len(text) }
		dst = p.switchTo(dst, sgr)
		dst = append(dst, text[:end]...)
		offset += ByteOffset(end)
		text = text[end:]
	}
	return dst
}

// suggestionSuffix is the history ghost text after the current command, or
// empty when suggestions are hidden or the completion no longer matches.
func (state *TermState) suggestionSuffix() SourceText {
	if !state.showSuggestion || len(state.historyComplete) <= len(state.currentCommand) || state.historyComplete[:len(state.currentCommand)] != state.currentCommand {
		return ""
	}
	return state.historyComplete[len(state.currentCommand):]
}

func (state *TermState) displayFrameCurrent() bool {
	suffix := state.suggestionSuffix()
	return len(state.displaySource) == len(state.currentCommand)+len(suffix) &&
		state.displaySource[:len(state.currentCommand)] == state.currentCommand &&
		state.displaySource[len(state.currentCommand):] == suffix
}

// commandStyleSpansInto styles the command's tokens, lexed once per edit
// (lineTokens), for syntax highlighting. Tokens tile the input when
// whitespace and comments are emitted, so byte offsets accumulate from
// lexeme lengths. A lex error leaves the command unstyled.
func (s *TermState) commandStyleSpansInto(dst []styleSpan, command SourceText) []styleSpan {
	if len(command) == 0 { return dst }
	tokens := s.lineTokens.get(command)
	if s.lineTokens.errAt >= 0 { return dst }

	commandLiteralIndex := -1
	firstTokenIsBinary := false
	if s.context.Pbm != nil {
		commandLiteralIndex = s.commandLiteralTokenIndex(tokens)
		_, firstTokenIsBinary = s.isFirstTokenBinary(tokens)
	}
	var offset ByteOffset
	for i, t := range tokens {
		var sgr string
		switch t.Type {
		case STRING, SINGLEQUOTESTRING, FORMATSTRING, FORMATSTRINGSTART, FORMATSTRINGMID, FORMATSTRINGEND, RUNE: sgr = "\033[31m"
		case UNFINISHEDSTRING, UNFINISHEDFORMATSTRING, UNFINISHEDSINGLEQUOTESTRING, UNFINISHEDRUNE: sgr = "\033[91m"
		case UNFINISHEDPATH: sgr = "\033[95m"
		case PATH: sgr = "\033[35m"
		case DATETIME: sgr = "\033[36m"
		case TRUE, FALSE: sgr = "\033[34m"
		case VARSTORE, ENVSTORE: sgr = "\033[32m"
		case VARRETRIEVE, ENVRETREIVE, ENVCHECK: sgr = "\033[33m"
		case LITERAL:
			underline := false
			if firstTokenIsBinary {
				if _, ok := BuiltInList[t.Lexeme]; ok || IsDefinitionDefined(t.Lexeme, s.stdLibDefs) { underline = true }
			}
			if i == commandLiteralIndex {
				sgr = "\033[4;34m"
			} else if underline {
				sgr = "\033[4m"
			}
		default:
			if i == commandLiteralIndex { sgr = "\033[4;34m" }
		}
		end := offset + ByteOffset(len(t.Lexeme))
		if sgr != "" { dst = append(dst, styleSpan{Start: offset, End: end, SGR: sgr}) }
		offset = end
	}
	return dst
}

// currentCompletions returns the matches to show below the command and the
// index highlighted while cycling, mirroring the legacy renderer's choice.
func (state *TermState) currentCompletions() ([]string, int) {
	matches := state.tabCompletions0
	if state.currentTabComplete != 0 { matches = state.tabCompletions1 }
	highlight := -1
	if state.tabCycleActive { highlight = state.tabCycleIndex }
	return matches, highlight
}

// appendCompletionMisses adds unknown cluster widths from completion matches
// to the frame's width batch so trailer rows can be painted exactly. Matches
// are joined with hard breaks, which resolve to nothing.
func (state *TermState) appendCompletionMisses(misses []string, columns Cells) []string {
	matches, _ := state.currentCompletions()
	if len(matches) == 0 { matches = state.abbrMessageLines() }
	if len(matches) == 0 { return misses }
	state.trailerSource = state.trailerSource[:0]
	for _, match := range matches {
		state.trailerSource = append(state.trailerSource, match...)
		state.trailerSource = append(state.trailerSource, '\n')
	}
	source := SourceText(state.trailerSource)
	if isAllPrintableAscii(source) { return misses }
	state.trailerAtoms = segmentAtomsInto(state.trailerAtoms[:0], source)
	state.trailerMisses = resolveCachedWidths(state.trailerMisses, source, state.trailerAtoms, &state.widthCache, &state.eligibilityCache, columns)
	return append(misses, state.trailerMisses...)
}

func (state *TermState) completionTrailerLines(availableRows int, hidden bool, columns Cells) ([]string, []highlightRange) {
	matches, highlight := state.currentCompletions()
	if hidden || availableRows <= 0 { return nil, nil }
	if len(matches) == 0 {
		// Without completions, a message about an abbreviation's quote.
		lines := state.abbrMessageLines()
		lines = lines[:min(len(lines), availableRows)]
		return lines, make([]highlightRange, len(lines))
	}
	return completionDisplayRowsPlain(matches, highlight, min(tabCompletionColumnLimit, availableRows), availableRows, int(columns))
}

// appendTrailerRow paints the atoms of line that fit in one row from column
// one. Widths come from the session cache or placeholders; nothing is probed.
func (state *TermState) appendTrailerRow(dst []byte, line SourceText, highlight highlightRange, columns Cells) []byte {
	state.trailerAtoms = segmentAtomsInto(state.trailerAtoms[:0], line)
	state.trailerMisses = resolveCachedWidths(state.trailerMisses, line, state.trailerAtoms, &state.widthCache, &state.eligibilityCache, columns)
	finishWidthResolution(line, state.trailerAtoms, &state.widthCache)
	state.trailerLayout = layoutAtomRowsInto(state.trailerLayout[:0], state.trailerAtoms, 0, columns)
	if len(state.trailerLayout) == 0 { return dst }
	styles := stylePainter{}
	if highlight.End > highlight.Start {
		styles.spans = []styleSpan{{Start: ByteOffset(highlight.Start), End: ByteOffset(highlight.End), SGR: "\033[7m"}}
	}
	row := state.trailerLayout[0]
	for j := row.AtomStart; j < row.AtomEnd; j++ {
		atom := state.trailerAtoms[j]
		if atom.Kind == AtomHardBreak { break }
		dst = styles.appendText(dst, atom.SourceStart, atom.displayText(line))
	}
	return dst
}

// anchorPrompt establishes the editing origin after the opaque prompt. A
// garbled reply cannot anchor anything, so move to a fresh line at column one
// and ask once more; a second bad reply means the terminal is unsupported.
// Silence is never an error here: the query blocks until a reply arrives.
func (state *TermState) anchorPrompt(writer io.Writer) error {
	row, col, err := state.queryCursorPosition(writer)
	if errors.Is(err, errMalformedCursorReport) {
		state.Logf("Prompt anchor: %s; re-anchoring on a fresh line\n", err)
		if _, err = io.WriteString(writer, "\r\n"); err != nil { return err }
		row, col, err = state.queryCursorPosition(writer)
	}
	if err != nil { return err }
	state.promptRow = row
	state.anchorCommandRegion(row, col)
	return nil
}
