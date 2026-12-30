------------------------------ MODULE Outcomes ------------------------------
\* The ways in which putting an entry under its new name can end: what the
\* calls say became of it, and what the message is. Commit ends in these ways,
\* and Cut starts from them, so that neither can assume something else.
\*
\* ok is no message. retry is one that says that nothing was moved. kept says
\* that all was done, but that no trash could take the old file. report is one
\* that names every place where something can be now.
Fates == {
    <<"moved", "ok">>, <<"moved", "kept">>, <<"moved", "report">>,
    <<"stayed", "retry">>, <<"stayed", "report">>,
    <<"unsure", "report">>}
Ends == {f[2] : f \in Fates}
\* The batch goes on after these.
Fine == {"ok", "kept"}
=============================================================================
