------------------------- MODULE ReplayMistakes ---------------------------
EXTENDS Replay
\* Every state satisfies the invariants, but one step skips two items.
SkipWork == << <<
    <<"none",    2, <<>>, "none", TRUE, TRUE>>,
    <<"waiting", 2, <<>>, "none", TRUE, TRUE>>,
    <<"running", 2, <<>>, "none", TRUE, TRUE>>,
    <<"done",    0, <<>>, "none", TRUE, TRUE>>
>> >>
===========================================================================
