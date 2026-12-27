import { useId, useState, type FormEvent } from 'react';
import { generatePath, Link, useOutletContext } from 'react-router';

import { createProjectRefusalText, useCreateProject, useProjects } from '../api/settings.ts';
import { isDemo } from '../demo/config.ts';
import { surfaceById } from '../app/navigation.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Panel } from './Sections.tsx';
import { useInSystemScope } from './SystemScope.tsx';

/** Projects is a real data surface; keeping it out of Placeholder preserves the chrome skeleton seam. */
export function Projects() {
  const { activeOrgId, orgPending } = useOutletContext<{ readonly activeOrgId: string; readonly orgPending?: boolean }>();
  const projects = useProjects(activeOrgId);
  const items = projects.isSuccess && projects.data !== null ? projects.data.items : [];
  // The system organisation holds exactly one project, the instance's own
  // configuration; the protected profile refuses another (permission-model
  // ADR, 2026-09-06 amendment), so the form is absent rather than refused.
  // While the answer is pending the form waits too: showing it and then
  // taking it away would lose whatever was typed in between.
  const scope = useInSystemScope(activeOrgId, null);
  const systemOrg = scope === 'system';
  const formReady = !isDemo && scope === 'ordinary';

  return (
    <div className="page page--chrome projects">
      <h1>Projects</h1>
      <p className="page__lede">
        Every project in this organisation. Open a project's matrix to work in it, or its settings
        to shape it.
      </p>
      {orgPending === true ? (
        <p role="status">Loading your organisation…</p>
      ) : activeOrgId === '' ? (
        <Panel id="projects-none" title="No organisation yet">
          <p role="status" className="hint-wrap">
            Ask an instance administrator to invite you to an organisation. They can create an
            organisation under Instance settings and manage access under Members. A change to
            your access ends the current session.
          </p>
        </Panel>
      ) : (
        <>
          {/* No tabs: the list and the form that adds to it are read
              together, so they stay one page. */}
          <Panel id="projects-list" title="Projects">
            {projects.isPending ? <p role="status">Loading projects…</p> : null}
            {projects.isError || projects.data === null ? (
              <Alert>Projects could not be loaded. Reload to try again.</Alert>
            ) : null}
            {projects.isSuccess && projects.data !== null && items.length === 0 ? (
              <p role="status">No projects yet. Create the first one below.</p>
            ) : null}
            {items.length === 0 ? null : <ProjectList org={activeOrgId} items={items} />}
          </Panel>
          {systemOrg ? (
            <p className="hint-wrap" role="status">
              This is the Hikyo system organisation: it holds this instance's own configuration
              and no other project. Create an organisation of your own under Instance settings
              for your projects.
            </p>
          ) : formReady ? (
            <NewProjectForm org={activeOrgId} />
          ) : null}
        </>
      )}
    </div>
  );
}

/** One list of project rows with their matrix and settings links, shared with the overview. */
export function ProjectList({
  org,
  items,
}: {
  readonly org: string;
  readonly items: readonly { readonly id: string; readonly name: string }[];
}) {
  return (
    <ul className="projects__list">
      {items.map((project) => (
        <li key={project.id}>
          <div>
            <strong>{project.name}</strong>
          </div>
          <span className="actions">
            <Link
              className="btn"
              to={generatePath(surfaceById('matrix').path, { org, project: project.id })}
            >
              Open matrix
            </Link>
            {/* Project settings addresses ONE project, so this is where it
                is reached from: no static sidebar entry could know which
                project to mean. */}
            <Link
              className="btn"
              aria-label={`Settings for ${project.name}`}
              to={generatePath(surfaceById('project-settings').path, { org, project: project.id })}
            >
              Settings
            </Link>
          </span>
        </li>
      ))}
    </ul>
  );
}

/**
 * NewProjectForm creates a project in the active organisation.
 *
 * Success and refusal never rest on colour: the created row is announced
 * through `role="status"` and a refusal is `role="alert"` text carrying the
 * glyph, naming the `manage-projects` capability the server checked.
 */
export function NewProjectForm({ org }: { readonly org: string }) {
  const create = useCreateProject(org);
  const nameId = useId();
  const [name, setName] = useState('');

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const trimmed = name.trim();
    if (trimmed === '') {
      return;
    }
    create.mutate({ name: trimmed }, { onSuccess: () => setName('') });
  };

  return (
    <form
      className="card panel projects__new"
      id="projects-new"
      tabIndex={-1}
      onSubmit={onSubmit}
      noValidate
      aria-labelledby="new-project-title"
    >
      <h2 id="new-project-title">New project</h2>
      {create.isError ? <Alert>{createProjectRefusalText(create.error)}</Alert> : null}
      {create.isSuccess ? (
        <p role="status">Project {create.data.name} created.</p>
      ) : null}
      <div className="field">
        <label htmlFor={nameId}>Project name</label>
        <input
          id={nameId}
          name="name"
          required
          value={name}
          onChange={(event) => setName(event.target.value)}
        />
      </div>
      <Button
        variant="primary"
        type="submit"
        disabled={create.isPending || name.trim() === ''}
      >
        {create.isPending ? 'Creating…' : 'Create project'}
      </Button>
    </form>
  );
}
