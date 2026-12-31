-------------------------- MODULE RecoveryMistakes --------------------------
EXTENDS Recovery
\* Name the path that the entry had when we started.
TrustPath == "first"
\* Do not look again once the entry is in the trash.
TrustInfo == "nothing"
=============================================================================
