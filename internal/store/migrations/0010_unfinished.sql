-- unfinished marks an OFFBOARDING cluster whose onboarding never became READY. Its
-- ArgoCD can be the wrong one, so a change of the url of the ArgoCD instance empties
-- its record_servers, as it does for an ONBOARDING cluster. Before this, only an
-- adopted cluster could go from ONBOARDING to OFFBOARDING, and it has no such list.
-- So false is right for every row that is there.
ALTER TABLE clusters ADD COLUMN unfinished boolean NOT NULL DEFAULT false;

-- records_forgotten says that such a change of the url emptied a list that was not
-- empty. The records can still be there.
ALTER TABLE clusters ADD COLUMN records_forgotten boolean NOT NULL DEFAULT false;

-- attempt is new each time an onboard or an adopt call writes the row. Such a call
-- can lose the cluster lock and go on. With this it sees that the row is not its own
-- any more. A counter in the row would start again when the row is deleted. An older
-- build does not change it when it onboards a name again.
ALTER TABLE clusters ADD COLUMN attempt uuid NOT NULL DEFAULT gen_random_uuid();
