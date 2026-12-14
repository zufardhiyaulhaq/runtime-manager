-- unfinished marks an OFFBOARDING cluster whose onboarding never became READY. Its
-- ArgoCD can be the wrong one, so a change of the url of the ArgoCD instance empties
-- its record_servers, as it does for an ONBOARDING cluster. Before this, only an
-- adopted cluster could go from ONBOARDING to OFFBOARDING, and it has no such list.
-- So false is right for every row that is there.
ALTER TABLE clusters ADD COLUMN unfinished boolean NOT NULL DEFAULT false;
