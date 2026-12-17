// Design: a d3-style SVG drawing library written as mshell definitions.
// Build: typst compile ai/d3.typ

#set document(title: "A d3-style SVG library for mshell", author: "Claude (draft for Mitchell)")
#set page(paper: "us-letter", margin: (x: 1in, y: 1in), numbering: "1")
#set text(font: "Libertinus Serif", size: 11pt)
#set par(justify: true, leading: 0.62em)
#show table: set par(justify: false)
#show table: set text(size: 9.5pt)
#set heading(numbering: "1.1")
#show heading.where(level: 1): it => { v(0.8em); it; v(0.3em) }
#show raw: set text(font: "DejaVu Sans Mono", size: 0.86em)
#set raw(syntaxes: "msh.sublime-syntax")
#show raw.where(block: true): it => block(
  fill: luma(245), inset: 8pt, radius: 3pt, width: 100%, it,
)

#let callout(kind, body) = block(
  width: 100%, inset: (left: 10pt, rest: 8pt), stroke: (left: 2pt + luma(120)),
  fill: luma(250),
  [*#kind.* #body],
)
#let decision(body) = callout("Decision", body)
#let note(body) = callout("Note", body)
#let question(n, title, body) = block(
  width: 100%, inset: (left: 10pt, rest: 8pt), stroke: (left: 2pt + rgb("#b5651d")),
  fill: rgb("#fbf6ef"),
  [*Q#n. #title* #body],
)
#let principle(n, title, body) = block(
  width: 100%, inset: (left: 10pt, rest: 8pt), stroke: (left: 2pt + rgb("#30638e")),
  fill: rgb("#f3f6fa"),
  [*P#n. #title* #body],
)
#let tbl(..args) = table(inset: 5pt, stroke: 0.4pt + luma(180), ..args)

#align(center)[
  #text(size: 20pt, weight: "bold")[A d3-style SVG library for mshell]
  #v(0.3em)
  #text(size: 11pt)[Design draft --- 2026-12-17, branch `d3-svg-design`]
  #v(0.2em)
  #text(size: 10pt, style: "italic")[Written by Claude from the mshell docs on `main` (1396592), mplot's docs,
  and a working prototype (`ai/d3-prototype.msh`) run with msh v0.14.0.]
]

#v(1em)

= Summary

mplot describes a chart with settings and hands it to gnuplot, so a chart can only be what gnuplot can draw.
This design goes the other way, as d3 does: a figure is built from lines, text, shapes and curves,
and an axis or a legend is nothing more than a few of those put together.

The library is a set of ordinary mshell definitions that build an SVG picture as a value and then write it out.
Nothing in it is dynamic: no browser, no JavaScript, no selections, no enter and exit.

The figure below was drawn by the prototype.
Its whole source is in @example.

#figure(
  image("d3-example.svg", width: 100%),
  caption: [Output of `ai/d3-example.msh`. The data is made up.],
)

One line of it shows the style. This draws the dots on the left panel:

```msh
@top (p! @p :x? @p :y? 1.6 circle) map group "white" fill "#4e79a7" stroke
```

A list of points becomes a list of circles with `map`, `group` makes them one picture,
and `fill` and `stroke` come after the thing they change.

The design rests on five decisions.

#tbl(
  columns: (auto, 1fr),
  [*Decision*], [*In short*],
  [A picture is a value], [Every shape word leaves a `Node` on the stack. Nothing is written until `render`.],
  [Changes come after], [`"red" fill` takes a node and gives back another node. The first one is unchanged.],
  [`map` replaces the data join], [One datum in, one node out. d3's `selection.data().join()` is not needed for a static image.],
  [Words and quotations, not objects], [A curve is a word from points to path segments. A formatter is a quotation. A scale is a record of three quotations.],
  [Types where they catch mistakes], [A date scale refuses a number at check time. SVG's open set of attributes stays as strings.],
)

The prototype is 63 definitions in 479 lines.
It type checks, and it draws the figure above in about 60 ms.
What it does not cover is listed in @status.
Writing it turned up nine places where mshell itself got in the way; they are in @gaps, and the ones that need a decision from you are in @questions.

= What is kept from d3, and what is not

#tbl(
  columns: (1fr, 1.25fr),
  [*d3*], [*Here*],
  [`selection.append("circle")`], [`circle`, a word that leaves a node],
  [`.attr("fill", "red")` chained], [`"red" fill` written after the node],
  [`.data(d).join("circle")` and `d => ...`], [`@data (...) map`],
  [`scaleLinear().domain().range()`], [`0 100 span @plot xSpan linear`, giving a `Scale[float]`],
  [`scale.ticks(n)`, `scale.tickFormat(n)`], [`ticksOf`, `labelOf`],
  [`line().x().y().curve(curveMonotoneX)`], [`@data (...) (...) points curveMonotoneX path`],
  [`area()`], [`@top @bottom (curveMonotoneX) area path`],
  [`axisBottom(x)`], [`axisBottom`, an ordinary definition of about 20 lines],
  [margin convention], [`Box`, `inset`, `xSpan`, `ySpan`],
  [`d3.format`, `d3.timeFormat`], [a quotation: `(1 toFixed)`, `("Jan 2" dateFmt)`],
  [`d3.extent`, `d3.ticks`, `nice()`], [`extent`, `extentBy`, `ticks`, `nice`, all on a `Span`],
  [enter, update, exit, transitions, events, zoom, drag], [left out: they only matter for a page that changes],
)

d3 needs the data join because the page already holds elements from the last draw.
A script that writes a file starts from nothing every time, so each datum simply becomes a node.

The other concatenative graphics language is PostScript.
Its words change a hidden graphics state: the current path, the current color, the current transform.
That reads well for one drawing, but a piece of a drawing cannot be stored, passed to a definition, or used twice.
Here every piece is a value on the stack, and SVG's `<g>` does what `gsave` and `grestore` do.

= Principles

#principle(1, "A picture is a value.")[
  Shape words leave a `Node`. A list of nodes becomes one node with `group`.
  A definition that draws an axis returns a `Node` like any other word, so it can be moved, restyled, or put in a list.
]

#principle(2, "Changes come after the thing, and never change it.")[
  `10 20 5 circle "red" fill` reads as "a circle, filled red".
  `fill` gives back another node; a node kept in a variable can be used again with a different color.
]

#principle(3, "Data becomes nodes with map.")[
  The quotation given to `map` is the drawing for one datum.
  `filter`, `groupBy`, `zip` and `enumerate` do the rest of what d3's selections do.
]

#principle(4, "Prefer a word or a quotation to a new kind of object.")[
  d3 has curve factories, format objects and scale objects with methods.
  Here a curve is `([Pt] -- [Seg])` and a formatter is `(float -- str)`.
  Anyone can write another one without touching the library.
]

#principle(5, "Use types where the mistake is likely, strings where SVG is open.")[
  Closed sets are enums: the path commands, the nine anchor positions.
  Attributes stay a dictionary of strings and numbers, so every SVG attribute works on day one.
]

#principle(6, "Nothing is private.")[
  The axis is written with the same `line`, `text` and `group` a user has.
  When the built-in axis is not what you want, copy its 20 lines and change them.
]

#principle(7, "SVG's coordinates, in points.")[
  x grows right and y grows down, as in SVG and d3. Scales do the flipping.
  One unit is one point (1/72 inch), so `7 fontSize` is 7 pt text in a figure placed at full size in a report.
]

#principle(8, "Few inputs on the stack.")[
  A word takes at most four positional inputs where it can.
  Past that, it takes a dictionary with optional keys, which mshell checks: a misspelled key is an error.
  Path commands are the exception, because they mirror SVG's.
]

= The picture <scene>

== Nodes

```msh
type AttrVal = str | int | float
enum Node = el str {AttrVal} [Node] | txt str | rawSvg str end
```

`el` is an element: its tag, its attributes, its children.
`txt` is text, escaped when written.
`rawSvg` is written as is, for the rare thing the library has no word for.
Because enum members are words, `"feGaussianBlur" {stdDeviation: 2} as {AttrVal} [] as [Node] el` already builds any element SVG has.
Everything else in this section is a shorter way to say that.

#tbl(
  columns: (auto, auto, 1fr),
  [*Word*], [*Signature*], [*Does*],
  [`attr`], [`(Node str AttrVal -- Node)`], [Set one attribute by name.],
  [`attrs`], [`(Node {AttrVal} -- Node)`], [Set several from a dictionary.],
  [`attrOf`], [`(Node str -- Maybe[AttrVal])`], [Read one.],
  [`group`], [`([Node] -- Node)`], [A `<g>` around the nodes.],
  [`svg`], [`(Num Num [Node] -- Node)`], [The root element: width and height in points.],
  [`render`], [`(Node -- str)`], [The SVG text.],
  [`inch`], [`(Num -- float)`], [Inches to points.],
)

`Num` is `int | float`. Every coordinate input takes either, so `0 0 100 50 rect` works without writing `0.0`.

== A change gives back another node

```msh
10 20 5 circle "red" fill base!
[ @base  @base "blue" fill ] group render w
```

This writes one red circle and one blue one.
`fill` copies the node's attribute dictionary before setting the key, so `base` is still red.
The copy is small (a circle has four or five attributes).
For a chart with many thousands of points, set the shared attributes once on the group, as the example above does.

A style is a dictionary, so it can be kept and reused:

```msh
{fill: "none", stroke: "#333", 'stroke-width': 1.5} as {AttrVal} thin!
0 0 10 10 line @thin attrs
```

== Attribute words

`attr` reaches every attribute. The common ones get a word, and a few of those add a type:

#tbl(
  columns: (auto, 1fr),
  [*Words*], [*Notes*],
  [`fill` `stroke` `fontFamily` `class`], [`(Node str -- Node)`. Colors are CSS strings in the first version (see Q5).],
  [`strokeWidth` `opacity` `fontSize`], [`(Node Num -- Node)`],
  [`noFill`], [`(Node -- Node)`. Same as `"none" fill`; every line chart needs it.],
  [`dash`], [`(Node [Num] -- Node)`. `[4 2] dash` writes `stroke-dasharray="4 2"`.],
  [`anchor`], [`(Node Compass -- Node)`. Which point of a text sits on its x and y (see @text).],
  [`translate` `rotate`], [`(Node Num Num -- Node)`, `(Node Num -- Node)`. See below for the order.],
)

Each transform word acts on the picture so far.
`0 0 10 10 rect 5 5 translate 45 rotate` moves the rectangle, then turns the moved rectangle about the origin.
The prototype writes `transform="rotate(45) translate(5,5)"`, which is how SVG spells that order.

== What a group passes down

SVG passes `fill`, `stroke`, the font and most other style attributes from a group to what is inside it.
That is why `... map group "#4e79a7" stroke` colors every dot.
Two facts about it are easy to trip on, and both showed up while writing the example:

- SVG draws no stroke unless told to. The first axis the prototype drew was invisible.
- A stroke set on a group also outlines the text inside it. The axis therefore sets the stroke on each line, not on its group.

Definitions in the library that draw lines set a stroke on those lines. Shape words set nothing.

== Writing the file

`render` gives text that is the same every time for the same picture:
attributes in alphabetical order, numbers with at most two decimals and no trailing zeros, one element per line.
A figure kept in git then shows a small diff when one number changes.

```msh
@figW @figH [@linePanel @barPanel] svg
    "Arial, Helvetica, sans-serif" fontFamily 7 fontSize
    render `figure.svg` writeFile
```

The root's width and height are written in points (`width="468pt"`) with a `viewBox` of the same numbers.
A PNG is one more command, and stays outside the library:

```msh
['rsvg-convert' '-d' '300' '-p' '300' '-o' 'figure.png' 'figure.svg']!
```

= Shapes and text <text>

#tbl(
  columns: (auto, auto, 1fr),
  [*Word*], [*Signature*], [*Notes*],
  [`line`], [`(Num Num Num Num -- Node)`], [x1 y1 x2 y2],
  [`rect`], [`(Num Num Num Num -- Node)`], [x y width height],
  [`circle`], [`(Num Num Num -- Node)`], [cx cy r],
  [`text`], [`(Num Num str -- Node)`], [x y string],
  [`path`], [`([Seg] -- Node)`], [see @paths],
  [`ellipse` `polyline` `polygon`], [], [not in the prototype],
)

Position comes first and the string last, the same as the other shapes.

`anchor` says which point of the text is placed on its x and y, with the same meaning as the anchor in mplot's `text` command:

```msh
enum Compass = north | south | east | west | northEast | northWest | southEast | southWest | center end

@px @py "Peak" text southWest anchor    # the text's lower left corner is at px, py
```

It sets `text-anchor` and a `dy` in em units (0.71em for the top edge, 0.32em for the middle), the same numbers d3's axes use.
`dominant-baseline` would say it more directly, but not every program that reads SVG follows it, which is why d3 uses `dy` too.

#note[
  The library cannot measure text. A browser can ask how wide a string is; a script writing a file has no font to ask.
  So nothing here centers a box around a label or wraps a line.
  Text is placed by its anchor, and a legend is laid out top to bottom with a fixed line height.
  See Q7.
]

= Paths and curves <paths>

== A path is a list

```msh
enum Seg = moveTo Num Num | lineTo Num Num | cubicTo Num Num Num Num Num Num | closePath end

[0 0 moveTo  10 0 lineTo  10 10 lineTo  closePath] path "none" fill "black" stroke
```

The members are words, so a list literal reads like SVG's own `M 0 0 L 10 0 L 10 10 Z`.
Because a path is a plain list, `+` joins two paths, `map` changes every segment, and `reverse` and slices work.
`quadTo` and `arcTo` are not in the prototype.

== Points

```msh
type Pt = {x: float, y: float}
def pt (Num Num -- new Pt)
def points ([a] (a -- float) (a -- float) -- [Pt])
```

`points` is d3's `line().x(...).y(...)`: one quotation gives x for a datum, the other gives y.

```msh
@monthly (:t? @sx at) (:load? @sy at) points top!
```

The checker checks each quotation against the element type of the list, so `:laod?` is an error before anything runs.

== A curve is a word

d3 passes a curve factory to a line generator.
Here a curve is any word of type `([Pt] -- [Seg])`, applied directly:

```msh
@top curveLinear    path     # straight segments
@top curveStepAfter path     # steps, as for interval data
@top curveMonotoneX path     # smooth, never overshoots; the one in the figure
```

`curveMonotoneX` in the prototype is the same method as d3's (25 lines).
`curveStepBefore`, `curveBasis`, `curveCatmullRom` and closed curves are not in the prototype.

== Areas

```msh
def area ([Pt] [Pt] ([Pt] -- [Seg]) -- new [Seg])

@top @base (curveMonotoneX) area path "#4e79a7" fill 0.15 opacity
```

An area is the outline between two rows of points: the top row drawn forward, the bottom row drawn backward, closed.
It takes the curve as a quotation and uses it for both rows.
A band between a low and a high series is the same call with two data rows, and a stacked area is one call per layer.

== Planned, on the same pattern

- Symbols for scatter plots are words `(Num -- [Seg])` that give an outline of that size around the origin: `6 symCross path @px @py translate`.
- `arc` gives the outline of a ring slice from a dictionary `{cx, cy, inner, outer, start, end}`; `pie` turns a list of numbers into start and end angles.
- An arrow is a line and a three point polygon worked out from the line's direction, with no SVG markers.

= Spans and boxes

Two small record types carry the geometry between words.

```msh
type Span = {from: float, to: float}
type Box  = {x: float, y: float, w: float, h: float}
```

#tbl(
  columns: (auto, auto, 1fr),
  [*Word*], [*Signature*], [*Does*],
  [`span`], [`(Num Num -- new Span)`], [`from` may be larger than `to`.],
  [`extent`], [`([float] -- new Span)`], [Smallest to largest.],
  [`extentBy`], [`([a] (a -- float) -- new Span)`], [The same, of what the quotation gives.],
  [`include`], [`(Span Num -- new Span)`], [Widen to hold a value: `0 include`.],
  [`nice`], [`(Span int -- new Span)`], [Widen to whole tick steps.],
  [`ticks`], [`(Span int -- new [float])`], [About that many values at steps of 1, 2 or 5 times a power of ten.],
  [`box`], [`(Num Num Num Num -- new Box)`], [x y width height],
  [`inset`], [`(Box {top?, right?, bottom?, left?} -- new Box)`], [Shrink by margins. Missing keys are 0.],
  [`xSpan`], [`(Box -- new Span)`], [Left edge to right edge.],
  [`ySpan`], [`(Box -- new Span)`], [Bottom edge to top edge, so larger data is drawn higher.],
  [`splitCols`], [`(Box int Num -- [Box])`], [That many boxes side by side with a gap.],
)

A data range is worked on as a `Span` before any scale exists:

```msh
@monthly (:load?) extentBy 0 include 5 nice     # {from: 0, to: 1200}
```

d3 does this with methods on the scale (`.nice()`, `.domain([0, max])`).
Keeping it on the span means a scale never changes after it is made.

A `Box` replaces d3's margin arithmetic.
The figure's two panels come from one line, and each scale takes its range from a panel:

```msh
0 0 @figW @figH box {top: 22, right: 8, bottom: 22, left: 34} inset 2 40 splitCols panels!
@panels :0: left!
2026-01-01 2026-12-01 @left xSpan timeScale sx!
```

`splitRows`, and a `ySpanDown` for tables and heat maps, are not in the prototype.

= Scales <scales>

== The type

A scale places a datum on one axis.
An axis needs three more things from it: where the ticks go, what each tick says, and how wide one datum is.

```msh
enum Scale[a] = scaleOf {
    at:    (a -- float),      # the position of a datum
    ticks: (int -- [a]),      # about that many well placed datums
    label: (a int -- str),    # the text for a datum, given the number of ticks asked for
    band:  float              # the width one datum takes up; 0 for a continuous scale
} end
```

`a` is the type of the data: `Scale[float]`, `Scale[datetime]`, `Scale[str]`.

#tbl(
  columns: (auto, auto, 1fr),
  [*Word*], [*Signature*], [*Notes*],
  [`linear`], [`(Span Span -- new Scale[float])`], [data span, then range span],
  [`timeScale`], [`(datetime datetime Span -- new Scale[datetime])`], [first and last date, then range],
  [`band`], [`([str] Span Num -- new Scale[str])`], [names in order, range, share of each step left empty],
  [`at`], [`(a Scale[a] -- float)`], [`@d :t? @sx at`],
  [`ticksOf`], [`(Scale[a] int -- [a])`], [],
  [`labelOf`], [`(a Scale[a] int -- str)`], [],
  [`bandWidth`], [`(Scale[a] -- float)`], [],
  [`logScale` `pointScale`], [], [not in the prototype],
)

== What the type buys

The datum's type is checked against the scale's.
With `sx` a `Scale[float]`, the line `"b" @sx at` is refused before the script runs:

```
type error at line 6, column 9: 'at' expected float at argument 0, got str
```

One `axisBottom` works for every scale, because it only uses `at`, `ticksOf` and `labelOf`.
The bar panel and the line panel in the figure call the same definition, one with a `Scale[str]` and one with a `Scale[datetime]`.

A scale the library does not have is a dictionary literal. This is a square root scale, checked and run with the prototype:

```msh
{
    at: (sqrt 10.0 *),
    ticks: (drop [0.0 25.0 100.0]),
    label: (drop 0 toFixed) as (float int -- str),
    band: 0.0
} scaleOf sq!
```

== Other shapes this could have taken

#block(breakable: false)[
#tbl(
  columns: (1fr, 1.3fr),
  [*Alternative*], [*Why not*],
  [A bare quotation `(float -- float)`, as `scaleLinear` in the standard library is today],
  [An axis cannot ask it for ticks or labels. Every axis call would need them passed in.],
  [One enum of kinds: `linear ... | log ... | time ... | band ...`],
  [`at` would take `int | float | datetime | str` and fail at run time on the wrong one. Adding a scale means editing the library.],
  [A type and an `at` word per kind: `atLinear`, `atTime`],
  [Definitions cannot be overloaded, so every axis, grid and legend would exist once per kind.],
)
]

#decision[
  A `band` scale's `at` gives the *middle* of the band, where d3 gives its left edge.
  Then `at` means the same thing for every scale: where the tick and its label go.
  A bar is drawn from `at` minus half of `bandWidth`. See Q4.
]

= Axes and other parts

```msh
def axisBottom (Scale[a] Box {ticks?: int, label?: (a -- str), tickSize?: Num} -- Node)
def axisLeft   (Scale[a] Box {ticks?: int, label?: (a -- str), tickSize?: Num} -- Node)
def gridY      (Scale[a] Box int -- Node)
```

An axis takes the scale, the box it sits on the edge of, and options.
An empty `{}` takes every default; a misspelled option is a type error.

```msh
@sx @left {ticks: 12} axisBottom
@sy @left {ticks: 5, label: (0 toFixed)} axisLeft
@sy @left 5 gridY "#dddddd" stroke 0.5 strokeWidth
```

The whole of `axisBottom` in the prototype, to show there is nothing behind it:

```msh
def axisBottom (Scale[a] Box {ticks?: int, label?: (a -- str), tickSize?: Num} -- Node)
    s!, b!, o!
    @o :ticks 6 maybe n!
    @o :tickSize 3 maybe toFloat size!
    @o :label match
        just q : @q,
        none : (@s @n labelOf),
    end
    f!
    @b :y? @b :h? + y0!
    [
        @b :x? @y0 @b :x? @b :w? + @y0 line axisStroke "domain" class
        @s @n ticksOf (t!
            @t @s at px!
            [
                @px @y0 @px @y0 @size + line axisStroke
                @px @y0 @size + 2.0 + @t @f x text north anchor
            ] group "tick" class
        ) map group
    ] group "axis" class
end
```

Each part carries a class (`axis`, `domain`, `tick`, `grid`), so a `<style>` element can restyle them where the reader of the SVG supports CSS.

A title, an axis label or a note is a `text`. The library adds no word for them.

Planned, each returning a `Node`: `axisTop`, `axisRight`, `gridX`, and `legend`, which takes a list of `{label: str, sample: Node}` so the sample is the real line or symbol with its real style.

= Data

Any list works with `map` and `points`. Three forms were tried with the prototype.

A list of dictionaries, as in the example:

```msh
@monthly (d! @d :t? @sx at  @d :load? @sy at  1.6 circle) map group
```

A `Grid`, by column, with `zip`:

```msh
@g :t? (@sx at) map  @g :v? (@sy at) map  (pt) zip curveLinear path
```

A `Grid`, by row. `map` on a grid has to give rows back, so the rows are reached by number (see gap 7):

```msh
@g gridRows seq (i! @g @i nth r!  @r :t? @sx at  @r :v? @sy at  2 circle) map group
```

One line per series is `groupBy` on the series name, then `keyValues`, then one `points ... path` per group.

= The example in full <example>

This is `ai/d3-example.msh` without its data.
`monthly` is a list of `{t: datetime, load: float}` and `buildings` a list of `{name: str, eui: float}`.

```msh
# The figure is 6.5 by 2.6 inches. Two plot boxes sit side by side inside it.
6.5 inch figW! 2.6 inch figH!
0 0 @figW @figH box {top: 22, right: 8, bottom: 22, left: 34} inset 2 40 splitCols panels!
@panels :0: left! @panels :1: right!

# Left: a line over time, with the area under it.
2026-01-01 2026-12-01 @left xSpan timeScale sx!
@monthly (:load?) extentBy 0 include 5 nice @left ySpan linear sy!

@monthly (:t? @sx at) (:load? @sy at) points top!
@monthly (:t? @sx at) (drop 0.0 @sy at) points base!

[
    @sy @left 5 gridY "#dddddd" stroke 0.5 strokeWidth
    @top @base (curveMonotoneX) area path "#4e79a7" fill 0.15 opacity
    @top curveMonotoneX path noFill "#4e79a7" stroke 1.25 strokeWidth
    @top (p! @p :x? @p :y? 1.6 circle) map group "white" fill "#4e79a7" stroke
    @sx @left {ticks: 12} axisBottom
    @sy @left {ticks: 5, label: (0 toFixed)} axisLeft
    @left :x? @left :y? 8.0 - "Peak cooling load (tons)" text southWest anchor
] group linePanel!

# Right: one bar per building.
@buildings (:name?) map @right xSpan 0.3 band bx!
0 200 span @right ySpan linear by!
@bx bandWidth bw!

[
    @by @right 4 gridY "#dddddd" stroke 0.5 strokeWidth
    @buildings (d!
        @d :name? @bx at @bw 2.0 / - left0!
        @d :eui? @by at top0!
        [
            @left0 @top0 @bw 0.0 @by at @top0 - rect "#f28e2b" fill
            @left0 @bw 2.0 / + @top0 3.0 - @d :eui? 0 toFixed text south anchor
        ] group
    ) map group
    @bx @right {} axisBottom
    @by @right {ticks: 4} axisLeft
    @right :x? @right :y? 8.0 - "Energy use intensity (kBtu/ft²)" text southWest anchor
] group barPanel!

@figW @figH [@linePanel @barPanel] svg
    "Arial, Helvetica, sans-serif" fontFamily 7 fontSize
    render w
```

The list literal is what makes this read as a drawing: each line inside `[ ]` leaves one node, back to front.

= Designs set aside

#tbl(
  columns: (1fr, 1.5fr),
  [*Design*], [*Why not*],
  [Words that write SVG text as they run],
  [Shortest to build. But a piece cannot be stored, restyled, moved or reordered once written, so no axis or legend could be an ordinary definition.],
  [d3's selection: a value holding data and elements, with attribute words that take a constant or a quotation of the datum],
  [The type system page says a parameter may be a union with a quotation in it, such as `Num | (a -- Num)`, so this could be typed; I did not try it. It is one more kind of value to learn, and `map` over a quotation already does the job in fewer words.],
  [One enum member per shape: `circle float float float | rect ...`],
  [Checks each shape's own attributes, but every SVG element and attribute not listed is out of reach. The shape words' signatures already check the inputs.],
  [A hidden current path and current color, as in PostScript],
  [A piece of a drawing stops being a value (section 2).],
  [A path kept on the stack and extended by each word: `newPath 0 0 moveTo 10 0 lineTo`],
  [`each` and `map` give the quotation a stack of its own, so a path cannot be carried through a loop on the stack. A list of segments works with `map` and `+`.],
)

= Where mshell got in the way <gaps>

Found while writing the prototype. Roughly in order of how much they cost.

+ *A script cannot load a second file.*
  The prototype is run as the init file: `MSHINIT=ai/d3-prototype.msh msh ai/d3-example.msh`.
  That drops your own `init.msh` for the run. `design/modules.md` is the fix; this library would be a first real user of it.

+ *Every name is global.*
  The natural name for a group is `g`, and your `init.msh` already defines `g`; the script refused to start.
  `x`, `e`, `title`, `lines`, `index`, `date`, `stack`, `round`, `select` and `join` are taken by builtins, so a chart library cannot use `title` or `stack`.
  Enum members are global too: the compass could not be `n s e w` because `e` is a builtin.
  A definition named `path` was accepted even though `path` is a type and a `match` keyword. The prototype uses it; say if that is not meant to work.

+ *An int and a float do not add.*
  `@y0 2 +` is an error when `y0` is a float; it must be `2.0`.
  Scales give floats, so in drawing code nearly every literal offset needs the `.0`.
  This was the most frequent error while writing the prototype and the example.

+ *No definition can take "any list of numbers".*
  A stored `[int]` does not fit `[int | float]`, and neither does a stored `[float]`.
  `extent` therefore takes `[float]` only, and integer data needs `(toFloat) map` first.
  `sum`, `min` and `max` do this as builtins; a definition cannot.

+ *`new` marks.*
  24 of the 63 definitions needed `new` on their output. The checker says exactly where, so it cost little, but it is most of what the checker said.
  One quotation needed a written type: `(drop) as (str int -- str)`.

+ *A type alias cannot take a parameter.*
  The axis options `{ticks?: int, label?: (a -- str), tickSize?: Num}` are written out in every axis signature, and `Scale[a]` is an enum with one member only because an alias could not carry the `a`.

+ *`map` on a `Grid` must give rows back.*
  There is no word that gives a grid's rows as a list, so rows are reached with `gridRows seq (... nth ...) map`.

+ *Missing words.*
  `atan2`, `arcsin`, `arccos`, `exp`, and a `pi` constant, for arcs and arrows.
  For time ticks: the seconds of a datetime, adding months, and a datetime from year, month, day (the prototype formats a string and calls `toDt ?`).
  Either `cleave` style combinators would also help: `bi (a (a -- b) (a -- c) -- b c)` type checks as a definition today and removes the `d! @d ... @d ...` pattern.

+ *`toSvgPathStr` and `scaleLinear` in the standard library* overlap with this and would be replaced by it.

= Questions for you <questions>

#question(1, "Where does it live, and what is it called?")[
  Not in the standard library, I think: it adds about a hundred short global names (`line`, `text`, `fill`, `band`) to every script.
  The cost of loading it is not the reason; checking the prototype at startup takes under 10 ms.
  My suggestion is one file in this repository, `lib/` next to `std.msh`, loaded by the module system when that exists and by `MSHINIT` until then.
  It needs a name. "d3" promises more than it is.
]

#question(2, "Short names or prefixed names?")[
  The draft uses `circle`, `fill`, `linear`, `north`.
  The standard library's own enums prefix their members (`baseRed`, `keyEnter`) because names are global.
  `svgCircle` and `anchorNorth` would be safe anywhere but lose most of how @example reads.
  This depends on whether modules will give a file its own names.
]

#question(3, "Take int or float everywhere?")[
  The draft takes `Num` for every coordinate so `0 0 100 50 rect` works.
  The other choice is `float` only, which is stricter and matches gap 3.
]

#question(4, "Is the middle of the band right for a band scale's at?")[
  It differs from d3, and people who know d3 will expect the left edge.
]

#question(5, "Are CSS strings enough for color?")[
  `"#4e79a7" fill` and `"steelblue" fill` cover fixed colors and palettes (a palette is a list of strings).
  A `Color` enum (`rgb int int int`) is only needed to blend colors for a continuous color scale.
  `fill` could later take `str | Color`, which is a legal union.
]

#question(6, "Points as the unit?")[
  It fits figures placed in Word or Typst at a known size, as mplot's `w 6`, `h 3-1/2` and `fs 8` do.
  Pixels (96 per inch) is what d3 examples use.
]

#question(7, "How much to do about text width?")[
  Nothing, or an estimate from character count (about 0.55 em each) good enough to size a legend box.
]

#question(8, "A short form on top?")[
  This library is the layer of primitives.
  A later word that takes a grid and a few options and draws a whole chart would do what mplot does, with this underneath.
  Is that a goal, or do you want to keep mplot for quick plots?
]

= What exists now <status>

#tbl(
  columns: (auto, 1fr),
  [*File*], [*What it is*],
  [`ai/d3-prototype.msh`], [The definitions: 63 of them, 479 lines. A real mshell file, type checked and run with msh v0.14.0.],
  [`ai/d3-example.msh`], [The script in @example, with its data.],
  [`ai/d3-example.svg`], [What that script wrote. It is the figure on page 1.],
)

Checked by running, beyond the example: a node kept in a variable is unchanged by `fill`;
`attrs` with a stored style; the transform order; a path from a list literal; grid data by column and by row;
a hand written scale; and the refusal of a string given to a `Scale[float]`.

Not in the prototype, and so not yet shown to work:
log and point scales; time ticks other than month starts; `legend`; arcs, pies and symbols;
`quadTo` and `arcTo`; clipping; `axisTop`, `axisRight`, `gridX`; stacking and binning; any test.

A possible order of work, once the questions above are settled:

+ Nodes, attributes, shapes, text, paths, `render`, with tests on the SVG text.
+ Spans, boxes, `linear`, `band`, `timeScale` with proper time ticks, the four axes and two grids.
+ Curves, areas, symbols, arcs, `legend`, log scale.
+ Stacking and binning, color blending, and the short form in Q8 if wanted.
