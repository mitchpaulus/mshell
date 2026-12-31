-------------------- MODULE ResponsivenessMistakes --------------------
EXTENDS Responsiveness

WaitForOutput == Handle /\ ~(writing /\ queued)
WaitForJob == Handle /\ job = "none"
======================================================================
